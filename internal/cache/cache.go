// Package cache is the freshness engine: max-age reads over forge providers
// with singleflight, list fill-through and background polling.
package cache

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/noamsto/forged/forge"
)

type ReadOpts struct {
	MaxAge    time.Duration
	MaxAgeSet bool // false → Options.DefaultMaxAge; true with MaxAge 0 → fetch now
	Focus     bool
	Checks    bool
}

type Result struct {
	Changes   []forge.Change
	FetchedAt time.Time
	Negative  bool
}

type changeEntry struct {
	val       forge.Change
	ok        bool // false with a non-zero fetchedAt = negative (absent upstream)
	fetchedAt time.Time
	fullAt    time.Time // last real fetch; a probe revalidation bumps only fetchedAt
	// wroteStart is when the fetch whose result is stored started. It orders
	// racing fetches and is never snapshotted, so a loaded entry accepts any.
	wroteStart time.Time
	lastRead   time.Time
	loadedAt   time.Time // snapshot load time: delays eviction without leasing
	hotUntil   time.Time
	focusUntil time.Time
	q          int // quiet level: consecutive fetches that did not change the entry
	poll
	lastErr error

	// conv is the change's conversation, fetched on demand and never
	// snapshotted; convAt is zero when it is not to be served as fresh.
	conv      *forge.Conversation
	convAt    time.Time
	convStamp convStamp
	// convEpoch changes on Invalidate so a conversation fetch already in
	// flight cannot mark the entry fresh.
	convEpoch int
}

// staleConv stops the conversation counting as fresh, including one being fetched.
func (e *changeEntry) staleConv() {
	e.convAt = time.Time{}
	e.convEpoch++
}

// convStamp identifies the change state a conversation was fetched for.
type convStamp struct {
	updatedAt time.Time
	headSHA   string
}

func stampOf(c forge.Change) convStamp { return convStamp{c.UpdatedAt, c.Head.SHA} }

func (s convStamp) equal(o convStamp) bool {
	return s.updatedAt.Equal(o.updatedAt) && s.headSHA == o.headSHA
}

// negative reports a definitive absence; a never-fetched entry is not negative.
func (e *changeEntry) negative() bool { return !e.ok && !e.fetchedAt.IsZero() }

type listEntry struct {
	refs          []forge.ChangeRef
	listFetchedAt time.Time
	fullAt        time.Time
	wroteStart    time.Time
	lastRead      time.Time
	loadedAt      time.Time
	// dormant: a by-branch list that cannot change on its own, so the
	// scheduler leaves it alone until it is re-heated.
	dormant     bool
	emptyStreak int
	q           int // quiet level: consecutive fetches that did not change the list
	poll
	lastErr error
}

type Cache struct {
	o         Options
	providers map[string]forge.Provider
	batchers  map[string]*batcher
	flights   singleflight.Group

	mu           sync.Mutex
	changes      map[forge.Key]*changeEntry
	lists        map[forge.Key]*listEntry
	inflightList map[forge.RepoRef]chan struct{}  // closed when that repo-open fetch has stored
	paused       map[string]*forge.RateLimitError // by provider name, until RetryAfter
	viewers      map[string]string                // authenticated login by provider name
	refreshing   map[string]bool                  // background refreshes in flight, by key
	subs         map[*subscriber]struct{}
	events       eventLog
	meter        meter
}

// New builds a Cache over providers keyed by forge+"/"+host (e.g. "github/github.com").
func New(providers map[string]forge.Provider, o Options) *Cache {
	c := &Cache{
		o:            o,
		providers:    providers,
		batchers:     make(map[string]*batcher, len(providers)),
		changes:      map[forge.Key]*changeEntry{},
		lists:        map[forge.Key]*listEntry{},
		inflightList: map[forge.RepoRef]chan struct{}{},
		paused:       map[string]*forge.RateLimitError{},
		viewers:      map[string]string{},
		refreshing:   map[string]bool{},
		subs:         map[*subscriber]struct{}{},
		events:       newEventLog(o.Clock.Now(), o.EventBuffer),
		meter:        meter{calls: map[string]int{}},
	}
	for name, p := range providers {
		c.batchers[name] = newBatcher(name, p, o.Clock, o.BatchWindow, o.FetchTimeout, &c.meter)
	}
	return c
}

// Read returns k's value, fetching it when the cached one is older than the
// effective max-age. An absent change key returns forge.ErrNotFound.
func (c *Cache) Read(ctx context.Context, k forge.Key, o ReadOpts) (Result, error) {
	name, err := c.provider(k)
	if err != nil {
		return Result{}, err
	}
	maxAge := c.o.DefaultMaxAge
	if o.MaxAgeSet {
		maxAge = o.MaxAge
	}

	c.mu.Lock()
	c.touch(k, o.Focus)
	fresh := c.fresh(k, maxAge)
	var listDone chan struct{}
	if !fresh && !k.IsList() && maxAge > 0 && !c.servableStale(k, maxAge) {
		listDone = c.inflightList[k.Repo]
	}
	var staleMembers []forge.ChangeRef
	if !fresh && k.IsList() {
		staleMembers = c.staleMembers(k, maxAge)
	}
	stale := !fresh && c.servableStale(k, maxAge)
	c.mu.Unlock()

	if listDone != nil {
		select {
		case <-listDone:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		c.mu.Lock()
		fresh = c.fresh(k, maxAge)
		c.mu.Unlock()
	}
	if !fresh && stale {
		c.refreshAsync(name, k, staleMembers)
		fresh = true
	}
	if !fresh {
		c.mu.Lock()
		rl := c.pause(name)
		c.mu.Unlock()
		if rl != nil {
			return Result{}, rl
		}
		if err = c.fetch(ctx, name, k, staleMembers); err != nil {
			return Result{}, err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result(k)
}

// fetch refreshes k from upstream, coalescing concurrent callers per key.
func (c *Cache) fetch(ctx context.Context, name string, k forge.Key, staleMembers []forge.ChangeRef) error {
	if len(staleMembers) > 0 {
		return c.flight(ctx, "members:"+k.String(), c.o.FetchTimeout, func(context.Context) error {
			return c.fetchChanges(name, staleMembers)
		})
	}
	return c.flight(ctx, k.String(), c.fetchTimeout(k), func(fctx context.Context) error {
		if k.IsList() {
			return c.fetchList(fctx, name, k)
		}
		return c.fetchChanges(name, []forge.ChangeRef{{Repo: k.Repo, Number: k.Number}})
	})
}

// servableStale reports whether k holds a previously fetched value that a
// maxAge > 0 read may return while a background refresh runs. Negative,
// invalidated (zero fetchedAt) and last-refresh-failed entries are not served,
// so a persistent upstream error reaches the caller. Requires c.mu.
func (c *Cache) servableStale(k forge.Key, maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	if k.IsList() {
		e := c.lists[k]
		if e == nil || e.listFetchedAt.IsZero() || blocksStale(e.lastErr) || c.listNegative(k, e) {
			return false
		}
		// A dropped or evicted member would vanish from the served list.
		for _, r := range e.refs {
			if m := c.changes[forge.ChangeKey(r.Repo, r.Number)]; m == nil || !m.ok || m.fetchedAt.IsZero() {
				return false
			}
		}
		return true
	}
	e := c.changes[k]
	return e != nil && e.ok && !e.fetchedAt.IsZero() && !blocksStale(e.lastErr)
}

// blocksStale reports whether a recorded fetch error stops stale serving. A
// rate-limit pause is provider-wide and handled by refreshAsync, so it must
// not make keys that happened to see the 429 behave differently.
func blocksStale(err error) bool {
	var rl *forge.RateLimitError
	return err != nil && !errors.As(err, &rl)
}

// refreshAsync starts a coalesced background refresh of k unless the provider
// is rate-limit paused. A failure is recorded as the entry's lastErr, which
// makes the next read fetch synchronously and surface it.
func (c *Cache) refreshAsync(name string, k forge.Key, staleMembers []forge.ChangeRef) {
	c.mu.Lock()
	skip := c.pause(name) != nil || c.refreshing[k.String()]
	if !skip {
		c.refreshing[k.String()] = true
	}
	c.mu.Unlock()
	if skip {
		return
	}
	go func() {
		_ = c.fetch(context.Background(), name, k, staleMembers)
		c.mu.Lock()
		delete(c.refreshing, k.String())
		c.mu.Unlock()
	}()
}

func (c *Cache) provider(k forge.Key) (string, error) {
	if k.Kind == forge.KindQuery {
		// Query keys name only the forge; pick its lowest-sorting host for determinism.
		names := make([]string, 0, len(c.providers))
		for name := range c.providers {
			if strings.HasPrefix(name, k.Repo.Forge+"/") {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			return names[0], nil
		}
	} else if name := k.Repo.Forge + "/" + k.Repo.Host; c.providers[name] != nil {
		return name, nil
	}
	return "", fmt.Errorf("%s: %w", k, forge.ErrUnsupported)
}

// touch creates k's entry if needed and renews its lease. Requires c.mu.
func (c *Cache) touch(k forge.Key, focus bool) {
	now := c.o.Clock.Now()
	if k.IsList() {
		e := c.listEntry(k)
		lapsed := !c.leased(now, e.lastRead)
		e.lastRead = now
		if lapsed || focus {
			e.dormant, e.emptyStreak, e.q = false, 0, 0
		}
		return
	}
	e := c.changeEntry(k)
	lapsed := !c.leased(now, e.lastRead)
	e.lastRead = now
	if lapsed || focus {
		e.q = 0
	}
	if focus {
		e.focusUntil = now.Add(c.o.LeaseTTL)
	}
}

const maxQuiet = 3

// quieter returns the quiet level after a successful fetch at level q.
func quieter(q int, changed bool) int {
	if changed {
		return 0
	}
	return min(q+1, maxQuiet)
}

func (c *Cache) batcher(name string) *batcher {
	b, ok := c.batchers[name]
	if !ok {
		panic("cache: no batcher for provider " + name)
	}
	return b
}

func (c *Cache) knownProvider(name string) forge.Provider {
	p, ok := c.providers[name]
	if !ok {
		panic("cache: unknown provider " + name)
	}
	return p
}

// listEntry returns k's entry, creating an unfetched one. Requires c.mu.
func (c *Cache) listEntry(k forge.Key) *listEntry {
	e := c.lists[k]
	if e == nil {
		e = &listEntry{}
		c.lists[k] = e
	}
	return e
}

// changeEntry returns k's entry, creating an unfetched one. Requires c.mu.
func (c *Cache) changeEntry(k forge.Key) *changeEntry {
	e := c.changes[k]
	if e == nil {
		e = &changeEntry{}
		c.changes[k] = e
	}
	return e
}

// fresh reports whether k can be served from memory. Requires c.mu.
func (c *Cache) fresh(k forge.Key, maxAge time.Duration) bool {
	if maxAge <= 0 {
		return false
	}
	now := c.o.Clock.Now()
	if k.IsList() {
		e := c.listEntry(k)
		fetchedAt := c.listFetchedAt(e)
		if fetchedAt.IsZero() {
			return false
		}
		if c.listNegative(k, e) && !e.dormant {
			maxAge = min(maxAge, c.o.NegativeTTL)
		}
		return now.Sub(fetchedAt) < maxAge
	}
	e := c.changeEntry(k)
	if e.fetchedAt.IsZero() {
		return false
	}
	switch {
	case e.negative():
		maxAge = min(maxAge, c.o.NegativeTTL)
	case e.val.IsTerminal():
		maxAge = max(maxAge, c.o.TerminalTTL)
	}
	return now.Sub(e.fetchedAt) < maxAge
}

// listFetchedAt is the oldest of the list's own and its members' fetch times;
// zero when any part was never fetched or was marked stale. Requires c.mu.
func (c *Cache) listFetchedAt(e *listEntry) time.Time {
	oldest := e.listFetchedAt
	for _, ref := range e.refs {
		m := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]
		if m == nil || m.fetchedAt.IsZero() {
			return time.Time{}
		}
		if m.fetchedAt.Before(oldest) {
			oldest = m.fetchedAt
		}
	}
	return oldest
}

// listNegative: only an empty change-by-branch answer is negative. Requires c.mu.
func (c *Cache) listNegative(k forge.Key, e *listEntry) bool {
	return k.Kind == forge.KindByBranch && len(e.refs) == 0 && !e.listFetchedAt.IsZero()
}

// staleMembers returns the members of list k that need a refetch when the
// list part itself is still fresh; nil when the whole list must be fetched.
// Requires c.mu.
func (c *Cache) staleMembers(k forge.Key, maxAge time.Duration) []forge.ChangeRef {
	e := c.listEntry(k)
	if maxAge <= 0 || e.listFetchedAt.IsZero() || c.o.Clock.Now().Sub(e.listFetchedAt) >= maxAge {
		return nil
	}
	var stale []forge.ChangeRef
	for _, ref := range e.refs {
		mk := forge.ChangeKey(ref.Repo, ref.Number)
		if c.changes[mk] == nil || !c.fresh(mk, maxAge) {
			stale = append(stale, ref)
		}
	}
	return stale
}

// flight runs fn once per key across concurrent callers, bounded by timeout.
// The shared fetch runs detached from any one reader's ctx so a cancelling
// reader cannot fail the others that joined it.
func (c *Cache) flight(ctx context.Context, key string, timeout time.Duration, fn func(context.Context) error) error {
	_, err := flightValue(ctx, c, key, timeout, func(fctx context.Context) (struct{}, error) {
		return struct{}{}, fn(fctx)
	})
	return err
}

// flightValue is flight for a fn that returns a value every joined caller gets.
func flightValue[T any](ctx context.Context, c *Cache, key string, timeout time.Duration, fn func(context.Context) (T, error)) (T, error) {
	ch := c.flights.DoChan(key, func() (any, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		return fn(fctx)
	})
	select {
	case r := <-ch:
		v, _ := r.Val.(T)
		return v, r.Err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

func (c *Cache) fetchTimeout(k forge.Key) time.Duration {
	if k.IsList() {
		return c.o.ListFetchTimeout
	}
	return c.o.FetchTimeout
}

// fetchChanges fetches refs through the provider's batcher and applies each
// outcome. It returns the first per-ref error other than absence.
func (c *Cache) fetchChanges(name string, refs []forge.ChangeRef) error {
	got := c.batcher(name).do(refs, false)

	c.mu.Lock()
	defer c.mu.Unlock()
	failed := c.applyFetched(name, got)
	for _, ref := range refs {
		if err := failed[ref]; err != nil {
			return err
		}
	}
	return nil
}

// applyFetched records each outcome and returns the errors of the refs that
// failed for a reason other than absence. Requires c.mu.
func (c *Cache) applyFetched(name string, got map[forge.ChangeRef]outcome) map[forge.ChangeRef]error {
	now := c.o.Clock.Now()
	failed := map[forge.ChangeRef]error{}
	for ref, f := range got {
		switch {
		case f.Err == nil:
			c.store(f.start, now, []forge.Change{f.Change})
		case errors.Is(f.Err, forge.ErrNotFound):
			c.storeNegative(f.start, now, ref)
		default:
			if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil {
				e.lastErr = f.Err
			}
			c.notePause(name, f.Err)
			failed[ref] = f.Err
		}
	}
	return failed
}

func (c *Cache) fetchList(ctx context.Context, name string, k forge.Key) error {
	p := c.knownProvider(name)
	if k.Kind == forge.KindRepoOpen {
		done := make(chan struct{})
		c.mu.Lock()
		c.inflightList[k.Repo] = done
		c.mu.Unlock()
		defer func() {
			c.mu.Lock()
			delete(c.inflightList, k.Repo)
			c.mu.Unlock()
			close(done)
		}()
	}
	var changes []forge.Change
	var err error
	start := c.o.Clock.Now()
	switch k.Kind {
	case forge.KindRepoOpen:
		end := c.meter.begin(name, "ListOpen")
		changes, err = p.ListOpen(ctx, k.Repo)
		end()
	case forge.KindByBranch:
		end := c.meter.begin(name, "ByBranch")
		changes, err = p.ByBranch(ctx, k.Repo, k.Branch)
		end()
	default: // forge.KindQuery
		end := c.meter.begin(name, "Search")
		changes, err = p.Search(ctx, k.Query, k.Limit)
		end()
	}
	if err != nil {
		c.mu.Lock()
		c.notePause(name, err)
		c.listEntry(k).lastErr = err
		c.mu.Unlock()
		return err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.o.Clock.Now()
	changed := c.store(start, now, changes)
	refs := make([]forge.ChangeRef, len(changes))
	for i, ch := range changes {
		refs[i] = forge.ChangeRef{Repo: ch.Repo, Number: ch.Number}
	}
	if k.Kind == forge.KindRepoOpen {
		c.staleDropped(start, k.Repo, refs)
	}
	e := c.listEntry(k)
	if start.Before(e.wroteStart) {
		return nil
	}
	e.q = quieter(e.q, e.fullAt.IsZero() || len(changed) > 0 || !slices.Equal(e.refs, refs))
	e.refs = refs
	e.listFetchedAt, e.fullAt, e.wroteStart = now, now, start
	e.backoff, e.lastErr = 0, nil
	if k.Kind == forge.KindByBranch {
		c.decideDormancy(e, changes)
	}
	return nil
}

// decideDormancy updates e's dormancy from a by-branch result: all-terminal is
// dormant at once, empty is dormant after DeadAfter in a row, any open change
// clears it. Requires c.mu.
func (c *Cache) decideDormancy(e *listEntry, changes []forge.Change) {
	if len(changes) == 0 {
		e.emptyStreak++
		e.dormant = e.emptyStreak >= c.o.DeadAfter
		return
	}
	terminal := !slices.ContainsFunc(changes, func(ch forge.Change) bool { return !ch.IsTerminal() })
	e.dormant, e.emptyStreak = terminal, 0
}

// staleDropped zeroes fetchedAt of cached open changes of r that a fresh
// repo-open result started at start no longer holds, so their next read
// refetches. Requires c.mu.
func (c *Cache) staleDropped(start time.Time, r forge.RepoRef, open []forge.ChangeRef) {
	for k, e := range c.changes {
		if k.Repo != r || !e.ok || !e.val.IsOpen() || start.Before(e.wroteStart) {
			continue
		}
		if !slices.Contains(open, forge.ChangeRef{Repo: r, Number: k.Number}) {
			e.fetchedAt = time.Time{}
		}
	}
}

// store writes changes fetched by a call started at start through to their
// change entries and emits the events of each change that had a previous
// value; every fetch path applies its results here. An entry a later-started
// fetch already wrote keeps that newer value. It returns the refs whose
// stored value changed. Requires c.mu.
func (c *Cache) store(start, now time.Time, changes []forge.Change) map[forge.ChangeRef]bool {
	changed := map[forge.ChangeRef]bool{}
	for _, ch := range changes {
		e := c.changeEntry(forge.ChangeKey(ch.Repo, ch.Number))
		if start.Before(e.wroteStart) {
			continue
		}
		prev, hadPrev := e.val, e.ok
		e.val, e.ok, e.fetchedAt, e.fullAt, e.wroteStart = ch, true, now, now, start
		e.lastErr, e.backoff = nil, 0
		var events []forge.ChangeEvent
		if hadPrev {
			events = forge.Diff(prev, ch)
			c.emit(now, events)
		}
		diff := !hadPrev || len(events) > 0 || !prev.UpdatedAt.Equal(ch.UpdatedAt)
		e.q = quieter(e.q, diff)
		if diff {
			changed[forge.ChangeRef{Repo: ch.Repo, Number: ch.Number}] = true
		}
	}
	return changed
}

// storeNegative records a definitive absence found by a call started at
// start, unless a later-started fetch already wrote the entry. Requires c.mu.
func (c *Cache) storeNegative(start, now time.Time, ref forge.ChangeRef) {
	e := c.changeEntry(forge.ChangeKey(ref.Repo, ref.Number))
	if start.Before(e.wroteStart) {
		return
	}
	e.q = quieter(e.q, !e.negative())
	e.val, e.ok, e.fetchedAt, e.fullAt, e.wroteStart = forge.Change{}, false, now, now, start
	e.lastErr, e.backoff = nil, 0
	e.conv, e.convAt = nil, time.Time{}
}

// result builds k's Result from memory. Requires c.mu.
func (c *Cache) result(k forge.Key) (Result, error) {
	if !k.IsList() {
		e := c.changeEntry(k)
		if !e.ok {
			return Result{FetchedAt: e.fetchedAt, Negative: true}, fmt.Errorf("%s: %w", k, forge.ErrNotFound)
		}
		return Result{Changes: []forge.Change{e.val}, FetchedAt: e.fetchedAt}, nil
	}
	e := c.listEntry(k)
	res := Result{FetchedAt: c.listFetchedAt(e), Negative: c.listNegative(k, e)}
	for _, ref := range e.refs {
		if m := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; m != nil && m.ok {
			res.Changes = append(res.Changes, m.val)
		}
	}
	return res, nil
}
