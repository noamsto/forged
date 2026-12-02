// Package cache is the freshness engine: max-age reads over forge providers
// with singleflight, list fill-through and background polling.
package cache

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
	// checksUntil: a read asked for checks within LeaseTTL. checksAt is when
	// the stored checks were fetched or revalidated; zero when there are none
	// to serve. checksFullAt is when they were last really fetched.
	checksUntil  time.Time
	checksAt     time.Time
	checksFullAt time.Time
	// checksStart orders racing check fetches as wroteStart orders values, as
	// a later-started light fetch stores no checks; zero after a snapshot load
	// so a loaded entry accepts any. A list Invalidate may set it past
	// wroteStart: a fetch started in between then writes its value, checks
	// included, while checksAt stays zero, so those checks are never served.
	checksStart time.Time
	// The rollup and head SHA of the last stored checks, the sole source of
	// check events so they survive light fetches in between; cleared once
	// checks go unwanted or the change is absent.
	baseRollup forge.Rollup
	baseSHA    string
	hasBase    bool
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
	// commits are the change's commits, fetched on demand and never
	// snapshotted; commitsAt is zero when they are not to be served as fresh.
	commits      []forge.Commit
	commitsAt    time.Time
	commitsStamp convStamp
	// commitsEpoch changes on Invalidate so a commits fetch already in
	// flight cannot mark the entry fresh.
	commitsEpoch int
}

// staleConv stops the conversation counting as fresh, including one being fetched.
func (e *changeEntry) staleConv() {
	e.convAt = time.Time{}
	e.convEpoch++
}

// staleCommits stops the commits counting as fresh, including those of a fetch
// started before now.
func (e *changeEntry) staleCommits() {
	e.commitsAt = time.Time{}
	e.commitsEpoch++
}

// staleChecks stops the checks counting as fresh, including those of a checks
// fetch started before now.
func (e *changeEntry) staleChecks(now time.Time) {
	e.checksAt, e.checksFullAt, e.checksStart = time.Time{}, time.Time{}, now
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
	checksUntil   time.Time // a read asked for its members' checks within LeaseTTL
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
	batchers  map[batcherKey]*batcher
	flights   singleflight.Group

	mu           sync.Mutex
	changes      map[forge.Key]*changeEntry
	lists        map[forge.Key]*listEntry
	actions      map[forge.Key]*actionEntry
	runBase      map[forge.RepoRef]map[int64]runBaseEntry // per run, shared by every Runs and Run entry
	inflightList map[forge.RepoRef]chan struct{}          // closed when that repo-open fetch has stored
	paused       map[string]*forge.RateLimitError         // by provider name, until RetryAfter
	lastLimit    map[string]RateLimitEvent                // latest rate limit by provider name
	viewers      map[string]string                        // authenticated login by provider name
	refreshing   map[string]bool                          // background refreshes in flight, by key
	subs         map[*subscriber]struct{}
	events       eventLog
	meter        meter
}

// batcherKey names a provider's batcher of one fetch view.
type batcherKey struct {
	name   string
	checks bool
}

// New builds a Cache over providers keyed by forge+"/"+host (e.g. "github/github.com").
func New(providers map[string]forge.Provider, o Options) *Cache {
	c := &Cache{
		o:            o,
		providers:    providers,
		batchers:     make(map[batcherKey]*batcher, 2*len(providers)),
		changes:      map[forge.Key]*changeEntry{},
		lists:        map[forge.Key]*listEntry{},
		actions:      map[forge.Key]*actionEntry{},
		runBase:      map[forge.RepoRef]map[int64]runBaseEntry{},
		inflightList: map[forge.RepoRef]chan struct{}{},
		paused:       map[string]*forge.RateLimitError{},
		lastLimit:    map[string]RateLimitEvent{},
		viewers:      map[string]string{},
		refreshing:   map[string]bool{},
		subs:         map[*subscriber]struct{}{},
		events:       newEventLog(o.Clock.Now(), o.EventBuffer),
		meter:        meter{calls: map[string]int{}, lists: map[string]int{}},
	}
	for name, p := range providers {
		for _, checks := range []bool{false, true} {
			c.batchers[batcherKey{name, checks}] = newBatcher(name, p, forge.FetchOptions{Checks: checks}, o.Clock, o.BatchWindow, o.FetchTimeout, &c.meter)
		}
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
	if k.IsActions() {
		// Served only by ReadRefChecks, ReadRuns, ReadRun and ReadJob.
		return Result{}, fmt.Errorf("%s: %w", k, forge.ErrUnsupported)
	}
	maxAge := c.o.DefaultMaxAge
	if o.MaxAgeSet {
		maxAge = o.MaxAge
	}

	c.mu.Lock()
	c.touch(k, o.Focus, o.Checks)
	fresh := c.fresh(k, maxAge, o.Checks)
	stale := !fresh && c.servableStale(k, maxAge, o.Checks)
	var listDone chan struct{}
	if !fresh && !k.IsList() && maxAge > 0 && !stale {
		listDone = c.inflightList[k.Repo]
	}
	f := fetchReq{name: name, k: k, maxAge: maxAge, checks: o.Checks, trigger: "read"}
	if !fresh && k.IsList() {
		f.staleMembers = c.staleMembers(k, maxAge, o.Checks)
	}
	c.mu.Unlock()

	if listDone != nil {
		select {
		case <-listDone:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		c.mu.Lock()
		fresh = c.fresh(k, maxAge, o.Checks)
		c.mu.Unlock()
	}
	if !fresh && stale {
		c.refreshAsync(f)
		fresh = true
	}
	if !fresh {
		c.mu.Lock()
		rl := c.pause(name)
		c.mu.Unlock()
		if rl != nil {
			return Result{}, rl
		}
		if err = c.fetch(ctx, f); err != nil {
			return Result{}, err
		}
		if o.Checks {
			c.mu.Lock()
			missing := c.checksMissing(k)
			c.mu.Unlock()
			if len(missing) > 0 {
				if err = c.fetchMembers(ctx, name, k, missing, true); err != nil {
					return Result{}, err
				}
			}
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result(k)
}

// fetchReq is one reader's fetch of k: the members to refetch when the list
// part is still fresh, and whether the reader asked for checks.
type fetchReq struct {
	name         string
	k            forge.Key
	maxAge       time.Duration
	checks       bool
	staleMembers []forge.ChangeRef
	trigger      string // what started the fetch, for list-call attribution
}

// key names the reader's refresh; checks readers never share a light one.
func (f fetchReq) key() string { return viewKey(f.k.String(), f.checks) }

// viewKey suffixes a flight key with the fetch view.
func viewKey(key string, checks bool) string {
	if checks {
		return key + "|checks"
	}
	return key
}

// changeView reports whether change key k is fetched with checks now.
func (c *Cache) changeView(k forge.Key) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.o.Clock.Now()
	return c.checksWanted(now, k, c.checksMembers(now))
}

// fetch refreshes f.k from upstream, coalescing concurrent callers per key and
// view. Lists are always fetched light, so a checks read of a list then
// fetches with checks the members whose checks are not fresh.
func (c *Cache) fetch(ctx context.Context, f fetchReq) error {
	if len(f.staleMembers) > 0 {
		return c.fetchMembers(ctx, f.name, f.k, f.staleMembers, f.checks)
	}
	if !f.k.IsList() {
		return c.flight(ctx, viewKey(f.k.String(), c.changeView(f.k)), c.o.FetchTimeout, func(context.Context) error {
			return c.fetchChanges(f.name, []forge.ChangeRef{{Repo: f.k.Repo, Number: f.k.Number}})
		})
	}
	err := c.flight(ctx, f.k.String(), c.o.ListFetchTimeout, func(fctx context.Context) error {
		return c.fetchList(fctx, f.name, f.k, f.trigger)
	})
	if err != nil || !f.checks {
		return err
	}
	c.mu.Lock()
	members := c.checksStaleMembers(f.k, f.maxAge)
	c.mu.Unlock()
	if len(members) == 0 {
		return nil
	}
	return c.fetchMembers(ctx, f.name, f.k, members, true)
}

func (c *Cache) fetchMembers(ctx context.Context, name string, k forge.Key, refs []forge.ChangeRef, checks bool) error {
	return c.flight(ctx, viewKey("members:"+k.String(), checks), c.o.FetchTimeout, func(context.Context) error {
		return c.fetchChanges(name, refs)
	})
}

// servableStale reports whether k holds a previously fetched value that a
// maxAge > 0 read may return while a background refresh runs. Negative,
// invalidated (zero fetchedAt) and last-refresh-failed entries are not served,
// so a persistent upstream error reaches the caller; a checks read also needs
// checks present and not invalidated (zero checksAt). Requires c.mu.
func (c *Cache) servableStale(k forge.Key, maxAge time.Duration, checks bool) bool {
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
			if m := c.changes[forge.ChangeKey(r.Repo, r.Number)]; m == nil || !m.ok || m.fetchedAt.IsZero() ||
				checks && (m.val.Checks.Omitted || m.checksAt.IsZero()) {
				return false
			}
		}
		return true
	}
	e := c.changes[k]
	return e != nil && e.ok && !e.fetchedAt.IsZero() && !blocksStale(e.lastErr) &&
		(!checks || !e.val.Checks.Omitted && !e.checksAt.IsZero())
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
func (c *Cache) refreshAsync(f fetchReq) {
	c.mu.Lock()
	skip := c.pause(f.name) != nil || c.refreshing[f.key()]
	if !skip {
		c.refreshing[f.key()] = true
	}
	c.mu.Unlock()
	if skip {
		return
	}
	rf := f
	rf.trigger = "refresh"
	go func() {
		_ = c.fetch(context.Background(), rf)
		c.mu.Lock()
		delete(c.refreshing, f.key())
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

// touch creates k's entry if needed and renews its lease, and its checks
// lease on a checks read. Requires c.mu.
func (c *Cache) touch(k forge.Key, focus, checks bool) {
	now := c.o.Clock.Now()
	if k.IsList() {
		e := c.listEntry(k)
		lapsed := !c.leased(now, e.lastRead)
		e.lastRead = now
		if lapsed || focus {
			e.dormant, e.emptyStreak, e.q = false, 0, 0
		}
		if checks {
			e.checksUntil = now.Add(c.o.LeaseTTL)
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
	if checks {
		e.checksUntil = now.Add(c.o.LeaseTTL)
	}
}

// checksMembers returns the members of every list read with checks within
// LeaseTTL. Requires c.mu.
func (c *Cache) checksMembers(now time.Time) map[forge.ChangeRef]bool {
	members := map[forge.ChangeRef]bool{}
	for _, e := range c.lists {
		if now.Before(e.checksUntil) {
			for _, ref := range e.refs {
				members[ref] = true
			}
		}
	}
	return members
}

// checksWanted reports whether change key k is to be fetched with checks:
// read with checks, member of a list read with checks (members from
// checksMembers), or matched by a subscriber that receives check events.
// Requires c.mu.
func (c *Cache) checksWanted(now time.Time, k forge.Key, members map[forge.ChangeRef]bool) bool {
	if e := c.changes[k]; e != nil && now.Before(e.checksUntil) {
		return true
	}
	return members[forge.ChangeRef{Repo: k.Repo, Number: k.Number}] || c.subWantsChecks(k)
}

// partition splits refs by the view checksWanted picks for each. Requires c.mu.
func (c *Cache) partition(refs []forge.ChangeRef) (light, checks []forge.ChangeRef) {
	now := c.o.Clock.Now()
	members := c.checksMembers(now)
	for _, ref := range refs {
		if c.checksWanted(now, forge.ChangeKey(ref.Repo, ref.Number), members) {
			checks = append(checks, ref)
		} else {
			light = append(light, ref)
		}
	}
	return light, checks
}

const maxQuiet = 3

// quieter returns the quiet level after a successful fetch at level q.
func quieter(q int, changed bool) int {
	if changed {
		return 0
	}
	return min(q+1, maxQuiet)
}

func (c *Cache) batcher(name string, checks bool) *batcher {
	b, ok := c.batchers[batcherKey{name, checks}]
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

// fresh reports whether k can be served from memory; a checks read also needs
// the checks of k (or of every list member) fetched within maxAge. Requires c.mu.
func (c *Cache) fresh(k forge.Key, maxAge time.Duration, checks bool) bool {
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
		if checks && slices.ContainsFunc(e.refs, func(ref forge.ChangeRef) bool {
			return !c.checksFresh(now, c.changes[forge.ChangeKey(ref.Repo, ref.Number)], maxAge)
		}) {
			return false
		}
		if c.listNegative(k, e) && !e.dormant {
			maxAge = min(maxAge, c.o.NegativeTTL)
		}
		return now.Sub(fetchedAt) < maxAge
	}
	e := c.changeEntry(k)
	if e.fetchedAt.IsZero() || checks && !c.checksFresh(now, e, maxAge) {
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

// checksFresh reports whether e is absent upstream (nothing to check) or has
// checks fetched within maxAge, widened to TerminalTTL for a terminal change.
// Requires c.mu.
func (c *Cache) checksFresh(now time.Time, e *changeEntry, maxAge time.Duration) bool {
	switch {
	case e == nil:
		return false
	case e.negative():
		return true
	case e.checksAt.IsZero():
		return false
	case e.val.IsTerminal():
		maxAge = max(maxAge, c.o.TerminalTTL)
	}
	return now.Sub(e.checksAt) < maxAge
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
func (c *Cache) staleMembers(k forge.Key, maxAge time.Duration, checks bool) []forge.ChangeRef {
	e := c.listEntry(k)
	if maxAge <= 0 || e.listFetchedAt.IsZero() || c.o.Clock.Now().Sub(e.listFetchedAt) >= maxAge {
		return nil
	}
	var stale []forge.ChangeRef
	for _, ref := range e.refs {
		mk := forge.ChangeKey(ref.Repo, ref.Number)
		if c.changes[mk] == nil || !c.fresh(mk, maxAge, checks) {
			stale = append(stale, ref)
		}
	}
	return stale
}

// checksStaleMembers returns the members of list k whose checks are not fresh
// for maxAge; every member when maxAge is zero. Requires c.mu.
func (c *Cache) checksStaleMembers(k forge.Key, maxAge time.Duration) []forge.ChangeRef {
	now := c.o.Clock.Now()
	var stale []forge.ChangeRef
	for _, ref := range c.listEntry(k).refs {
		if maxAge <= 0 || !c.checksFresh(now, c.changes[forge.ChangeKey(ref.Repo, ref.Number)], maxAge) {
			stale = append(stale, ref)
		}
	}
	return stale
}

// checksMissing returns the present targets of k, the change or the list's
// members, holding no checks to serve after a checks fetch: their head moved
// under it, so its checks did not land. Requires c.mu.
func (c *Cache) checksMissing(k forge.Key) []forge.ChangeRef {
	refs := []forge.ChangeRef{{Repo: k.Repo, Number: k.Number}}
	if k.IsList() {
		refs = c.listEntry(k).refs
	}
	var missing []forge.ChangeRef
	for _, ref := range refs {
		if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil && e.ok && e.checksAt.IsZero() {
			missing = append(missing, ref)
		}
	}
	return missing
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

// fetchChanges fetches refs through the provider's batchers, each in the view
// it wants now, and applies each outcome. It returns the first per-ref error
// other than absence.
func (c *Cache) fetchChanges(name string, refs []forge.ChangeRef) error {
	got := c.fetchViews(name, refs, false)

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

// fetchViews partitions refs by view under c.mu, then fetches each non-empty
// view through its batcher, concurrently.
func (c *Cache) fetchViews(name string, refs []forge.ChangeRef, now bool) map[forge.ChangeRef]outcome {
	c.mu.Lock()
	light, checks := c.partition(refs)
	c.mu.Unlock()

	var wg sync.WaitGroup
	var lightGot, checksGot map[forge.ChangeRef]outcome
	if len(light) > 0 {
		wg.Go(func() { lightGot = c.batcher(name, false).do(light, now) })
	}
	if len(checks) > 0 {
		wg.Go(func() { checksGot = c.batcher(name, true).do(checks, now) })
	}
	wg.Wait()
	got := make(map[forge.ChangeRef]outcome, len(refs))
	maps.Copy(got, lightGot)
	maps.Copy(got, checksGot)
	return got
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
			c.notePause(name, "GetMany", f.Err)
			failed[ref] = f.Err
		}
	}
	return failed
}

func (c *Cache) fetchList(ctx context.Context, name string, k forge.Key, trigger string) error {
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
	var method string
	start := c.o.Clock.Now()
	switch k.Kind {
	case forge.KindRepoOpen:
		method = "ListOpen"
		end := c.meter.beginList(name, method, trigger)
		changes, err = p.ListOpen(ctx, k.Repo)
		end()
	case forge.KindByBranch:
		method = "ByBranch"
		end := c.meter.beginList(name, method, trigger)
		changes, err = p.ByBranch(ctx, k.Repo, k.Branch)
		end()
	default: // forge.KindQuery
		method = "Search"
		end := c.meter.beginList(name, method, trigger)
		changes, err = p.Search(ctx, k.Query, k.Limit)
		end()
	}
	if err != nil {
		c.mu.Lock()
		c.notePause(name, method, err)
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
// change entries and emits each change's events, check events first; every
// fetch path applies its results here. Values and checks are ordered apart,
// as a later-started light fetch stores no checks: an entry keeps the value
// of the latest-started fetch and the checks of the latest-started checks
// fetch for its head. It returns the refs whose stored value or checks
// changed. Requires c.mu.
func (c *Cache) store(start, now time.Time, changes []forge.Change) map[forge.ChangeRef]bool {
	changed := map[forge.ChangeRef]bool{}
	var members map[forge.ChangeRef]bool // computed on first need
	for _, ch := range changes {
		k := forge.ChangeKey(ch.Repo, ch.Number)
		e := c.changeEntry(k)
		prev, hadPrev := e.val, e.ok
		valueNewer := !start.Before(e.wroteStart)
		carried := false
		if valueNewer {
			if ch.Checks.Omitted && members == nil {
				members = c.checksMembers(now)
			}
			carried = c.applyValue(start, now, k, e, ch, members)
		}
		var events []forge.ChangeEvent
		if !ch.Checks.Omitted && !start.Before(e.checksStart) && e.ok && e.val.Head.SHA == ch.Head.SHA {
			events = c.applyChecks(start, now, e, ch)
		}
		if valueNewer && hadPrev {
			events = append(events, forge.Diff(withoutChecks(prev), withoutChecks(e.val))...)
		}
		c.emit(now, events)
		ref := forge.ChangeRef{Repo: ch.Repo, Number: ch.Number}
		if !valueNewer {
			if len(events) > 0 {
				e.q = 0
			}
			continue
		}
		diff := !hadPrev || len(events) > 0 || !prev.UpdatedAt.Equal(ch.UpdatedAt)
		// Gaining or losing checks resets the quiet level, and a light fetch
		// that carried checks over is not a poll of a checks-wanted entry.
		switch {
		case diff || prev.Checks.Omitted != e.val.Checks.Omitted:
			e.q = 0
		case !carried:
			e.q = quieter(e.q, false)
		}
		if diff {
			changed[ref] = true
		}
	}
	return changed
}

// applyValue writes the value of ch to e. A light ch keeps e's checks of the
// same head while they are wanted (members from checksMembers), reporting
// carried; a ch with checks leaves them to applyChecks. Requires c.mu.
func (c *Cache) applyValue(start, now time.Time, k forge.Key, e *changeEntry, ch forge.Change, members map[forge.ChangeRef]bool) (carried bool) {
	if ch.Checks.Omitted {
		wanted := c.checksWanted(now, k, members)
		if wanted && e.ok && !e.val.Checks.Omitted && e.val.Head.SHA == ch.Head.SHA {
			ch.Checks, carried = e.val.Checks, true
		} else {
			e.checksAt, e.checksFullAt = time.Time{}, time.Time{}
		}
		if !wanted {
			e.hasBase = false
		}
	}
	e.val, e.ok, e.fetchedAt, e.fullAt, e.wroteStart = ch, true, now, now, start
	e.lastErr, e.backoff = nil, 0
	return carried
}

// applyChecks writes the checks of ch, fetched by a call started at start, to
// e, which holds ch's head, and returns the check events from the baseline.
// Requires c.mu.
func (c *Cache) applyChecks(start, now time.Time, e *changeEntry, ch forge.Change) []forge.ChangeEvent {
	e.val.Checks = ch.Checks
	e.checksAt, e.checksFullAt, e.checksStart = now, now, start
	var events []forge.ChangeEvent
	if e.hasBase {
		events = forge.DiffChecks(e.baseRollup, e.baseSHA, e.val)
	}
	e.baseRollup, e.baseSHA, e.hasBase = ch.Checks.Rollup, ch.Head.SHA, true
	return events
}

// withoutChecks returns c as a light fetch returns it, so Diff skips checks.
func withoutChecks(c forge.Change) forge.Change {
	c.Checks = forge.Checks{Omitted: true}
	return c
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
	e.checksAt, e.checksFullAt, e.checksStart, e.hasBase = time.Time{}, time.Time{}, start, false
	e.lastErr, e.backoff = nil, 0
	e.conv, e.convAt = nil, time.Time{}
	e.commits, e.commitsAt = nil, time.Time{}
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
