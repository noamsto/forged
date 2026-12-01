package cache

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/noamsto/forged/forge"
)

// actionEntry caches one actions key; only the field of the key's kind is set.
type actionEntry struct {
	refChecks forge.RefChecks
	runs      forge.RunList
	run       forge.Run
	job       forge.Job
	ok        bool // false with a non-zero fetchedAt = negative (absent upstream)
	fetchedAt time.Time
	// wroteStart is when the fetch whose result is stored started; a fetch
	// started earlier is dropped.
	wroteStart time.Time
	lastRead   time.Time
	list       runsEntryState // a Runs or Run entry's last store, the baseline for run events
	poll
	lastErr error
}

func (e *actionEntry) negative() bool { return !e.ok && !e.fetchedAt.IsZero() }

// ReadRefChecks returns the check runs of ref's commit. An absent ref returns
// forge.ErrNotFound.
func (c *Cache) ReadRefChecks(ctx context.Context, repo forge.RepoRef, ref string, o ReadOpts) (forge.RefChecks, time.Time, error) {
	e, err := c.readAction(ctx, forge.RefChecksKey(repo, ref), o)
	return e.refChecks, e.fetchedAt, err
}

// ReadRuns returns the newest workflow runs of branch, or of every branch when
// branch is "".
func (c *Cache) ReadRuns(ctx context.Context, repo forge.RepoRef, branch string, o ReadOpts) (forge.RunList, time.Time, error) {
	e, err := c.readAction(ctx, forge.RunsKey(repo, branch), o)
	return e.runs, e.fetchedAt, err
}

func (c *Cache) ReadRun(ctx context.Context, repo forge.RepoRef, id int64, o ReadOpts) (forge.Run, time.Time, error) {
	e, err := c.readAction(ctx, forge.RunKey(repo, id), o)
	return e.run, e.fetchedAt, err
}

func (c *Cache) ReadJob(ctx context.Context, repo forge.RepoRef, id int64, o ReadOpts) (forge.Job, time.Time, error) {
	e, err := c.readAction(ctx, forge.JobKey(repo, id), o)
	return e.job, e.fetchedAt, err
}

// readAction returns a copy of k's entry, fetching it when the stored value is
// older than the effective max-age.
func (c *Cache) readAction(ctx context.Context, k forge.Key, o ReadOpts) (actionEntry, error) {
	name, ap, err := c.actionsProvider(k)
	if err != nil {
		return actionEntry{}, err
	}
	maxAge := c.o.DefaultMaxAge
	if o.MaxAgeSet {
		maxAge = o.MaxAge
	}

	c.mu.Lock()
	e := c.actionEntry(k)
	e.lastRead = c.o.Clock.Now()
	fresh := c.actionFresh(e, maxAge)
	rl := c.pause(name)
	c.mu.Unlock()

	if !fresh {
		if rl != nil {
			return actionEntry{}, rl
		}
		if err := c.flight(ctx, k.String(), c.o.FetchTimeout, func(fctx context.Context) error {
			return c.fetchAction(fctx, name, ap, k)
		}); err != nil {
			return actionEntry{}, err
		}
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	e = c.actionEntry(k)
	if e.negative() {
		return actionEntry{}, fmt.Errorf("%s: %w", k, forge.ErrNotFound)
	}
	return *e, nil
}

func (c *Cache) actionsProvider(k forge.Key) (string, forge.ActionsProvider, error) {
	name, err := c.provider(k)
	if err != nil {
		return "", nil, err
	}
	ap, ok := c.knownProvider(name).(forge.ActionsProvider)
	if !ok {
		return "", nil, fmt.Errorf("%s: actions: %w", name, forge.ErrUnsupported)
	}
	return name, ap, nil
}

// actionEntry returns k's entry, creating an unfetched one. Requires c.mu.
func (c *Cache) actionEntry(k forge.Key) *actionEntry {
	e := c.actions[k]
	if e == nil {
		e = &actionEntry{}
		c.actions[k] = e
	}
	return e
}

// actionFresh reports whether e can be served from memory. Requires c.mu.
func (c *Cache) actionFresh(e *actionEntry, maxAge time.Duration) bool {
	if maxAge <= 0 || e.fetchedAt.IsZero() {
		return false
	}
	if e.negative() {
		maxAge = min(maxAge, c.o.NegativeTTL)
	}
	return c.o.Clock.Now().Sub(e.fetchedAt) < maxAge
}

// runBaseFor returns repo's cache-wide run base, creating it. Requires c.mu.
func (c *Cache) runBaseFor(repo forge.RepoRef) map[int64]runBaseEntry {
	base := c.runBase[repo]
	if base == nil {
		base = map[int64]runBaseEntry{}
		c.runBase[repo] = base
	}
	return base
}

func actionMethod(kind forge.Kind) string {
	switch kind {
	case forge.KindRefChecks:
		return "RefChecks"
	case forge.KindRuns:
		return "Runs"
	case forge.KindRun:
		return "Run"
	case forge.KindJob:
		return "Job"
	default:
		panic("cache: not an actions kind: " + string(kind))
	}
}

// fetchAction fetches k upstream and stores the result. A failure other than
// absence keeps the stored value.
func (c *Cache) fetchAction(ctx context.Context, name string, ap forge.ActionsProvider, k forge.Key) error {
	start := c.o.Clock.Now()
	method := actionMethod(k.Kind)
	var v actionEntry
	var err error
	end := c.meter.begin(name, method)
	switch k.Kind {
	case forge.KindRefChecks:
		v.refChecks, err = ap.RefChecks(ctx, k.Repo, k.Ref)
	case forge.KindRuns:
		v.runs, err = ap.Runs(ctx, k.Repo, k.Branch)
	case forge.KindRun:
		v.run, err = ap.Run(ctx, k.Repo, k.ID)
	default: // forge.KindJob; actionMethod rejected every other kind
		v.job, err = ap.Job(ctx, k.Repo, k.ID)
	}
	end()

	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil && !errors.Is(err, forge.ErrNotFound) {
		c.notePause(name, method, err)
		c.actionEntry(k).lastErr = err
		return err
	}
	c.storeAction(start, c.o.Clock.Now(), k, v, err == nil)
	return nil
}

// storeAction writes the value of a fetch of k started at start, emitting the
// events it causes against the stored baseline; found false stores an absence.
// Requires c.mu.
func (c *Cache) storeAction(start, now time.Time, k forge.Key, v actionEntry, found bool) {
	e := c.actionEntry(k)
	if start.Before(e.wroteStart) {
		return
	}
	var evs []forge.ChangeEvent
	switch k.Kind {
	case forge.KindRefChecks:
		if found {
			v.refChecks.Ref = k.Ref
			if e.ok {
				evs = forge.DiffRefChecks(e.refChecks.Checks.Rollup, e.refChecks.SHA, v.refChecks)
			}
		}
		e.refChecks = v.refChecks
	case forge.KindRuns:
		if found {
			evs, e.list = diffRuns(k.Repo, e.list, c.runBaseFor(k.Repo), v.runs.Runs, start, true)
		} else {
			e.list = runsEntryState{}
		}
		e.runs = v.runs
	case forge.KindRun:
		if found {
			evs, e.list = diffRuns(k.Repo, e.list, c.runBaseFor(k.Repo), []forge.Run{v.run}, start, false)
		} else {
			e.list = runsEntryState{}
		}
		e.run = v.run
	default: // forge.KindJob
		e.job = v.job
	}
	e.ok, e.fetchedAt, e.wroteStart = found, now, start
	e.lastErr, e.backoff = nil, 0
	c.emit(now, evs)
}

// actionInterval is k's poll interval while watched: hot until a run is known
// completed or absent. Requires c.mu.
func (c *Cache) actionInterval(k forge.Key, e *actionEntry) time.Duration {
	if k.Kind == forge.KindRun && (e.negative() || e.ok && e.run.IsCompleted()) {
		return c.o.WarmInterval
	}
	return c.o.HotInterval
}

// planActions returns the due watched actions keys per unpaused provider; jobs
// are never polled. Requires c.mu.
func (c *Cache) planActions(now time.Time) map[string][]forge.Key {
	plans := map[string][]forge.Key{}
	for k, e := range c.actions {
		if k.Kind == forge.KindJob || !c.watched(k) {
			continue
		}
		name, _ := c.provider(k) // every cached key passed provider() on its first read
		if c.pause(name) != nil || !e.due(now, e.fetchedAt, c.actionInterval(k, e)) {
			continue
		}
		plans[name] = append(plans[name], k)
	}
	for _, keys := range plans {
		slices.SortFunc(keys, func(a, b forge.Key) int { return cmp.Compare(a.String(), b.String()) })
	}
	return plans
}

// pollActions refetches keys, joining a reader's in-flight fetch of each; a
// failed key backs off from its poll interval.
func (c *Cache) pollActions(ctx context.Context, name string, keys []forge.Key) {
	ap, _ := c.knownProvider(name).(forge.ActionsProvider) // planActions only holds keys of actions providers
	for _, k := range keys {
		if c.isPaused(name) {
			return
		}
		err := c.flight(ctx, k.String(), c.o.FetchTimeout, func(fctx context.Context) error {
			return c.fetchAction(fctx, name, ap, k)
		})
		if err == nil {
			continue
		}
		c.mu.Lock()
		if e := c.actions[k]; e != nil {
			e.fail(c.o.Clock.Now(), c.actionInterval(k, e), c.o.MaxBackoff)
		}
		c.mu.Unlock()
	}
}

// evictActions drops actions entries unread for EvictAfter and not watched,
// then prunes each repo's run base to the runs a surviving entry holds.
// Requires c.mu.
func (c *Cache) evictActions(now time.Time) {
	for k, e := range c.actions {
		if c.unread(now, e.lastRead, time.Time{}) && !c.watched(k) {
			delete(c.actions, k)
		}
	}
	held := map[forge.RepoRef]map[int64]bool{}
	hold := func(repo forge.RepoRef, id int64) {
		if held[repo] == nil {
			held[repo] = map[int64]bool{}
		}
		held[repo][id] = true
	}
	for k, e := range c.actions {
		if k.Kind == forge.KindRun {
			hold(k.Repo, k.ID)
		}
		for _, r := range e.runs.Runs {
			hold(k.Repo, r.ID)
		}
	}
	for repo, base := range c.runBase {
		for id := range base {
			if !held[repo][id] {
				delete(base, id)
			}
		}
		if len(base) == 0 {
			delete(c.runBase, repo)
		}
	}
}

// invalidateAction refetches actions key k now, even when fresh.
func (c *Cache) invalidateAction(ctx context.Context, k forge.Key) error {
	name, ap, err := c.actionsProvider(k)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if rl := c.pause(name); rl != nil {
		c.mu.Unlock()
		return rl
	}
	c.actionEntry(k).lastRead = c.o.Clock.Now()
	c.mu.Unlock()

	return c.flight(ctx, "invalidate:"+k.String(), c.o.FetchTimeout, func(fctx context.Context) error {
		return c.fetchAction(fctx, name, ap, k)
	})
}
