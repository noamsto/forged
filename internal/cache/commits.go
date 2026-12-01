package cache

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

// ReadCommits returns the changes of refs in order, each a copy with Commits
// attached; the cached values never hold any. The changes are read through the
// usual freshness rules of o. Commits are fetched, for all refs that lack a
// fresh set in a single provider call, when they are older than the effective
// max-age or were fetched for a different head or update time of the change.
// The first failing ref fails the call, an absent one with forge.ErrNotFound.
// A provider without commits yields forge.ErrUnsupported.
func (c *Cache) ReadCommits(ctx context.Context, refs []forge.ChangeRef, o ReadOpts) ([]forge.Change, error) {
	names := make([]string, len(refs))
	for i, ref := range refs {
		name, err := c.provider(forge.ChangeKey(ref.Repo, ref.Number))
		if err != nil {
			return nil, err
		}
		if _, ok := c.knownProvider(name).(forge.CommitsProvider); !ok {
			return nil, fmt.Errorf("%s: commits: %w", name, forge.ErrUnsupported)
		}
		names[i] = name
	}

	changes := make([]forge.Change, len(refs))
	errs := make([]error, len(refs))
	var wg sync.WaitGroup
	for i, ref := range refs {
		wg.Go(func() {
			res, err := c.Read(ctx, forge.ChangeKey(ref.Repo, ref.Number), o)
			if err != nil {
				errs[i] = err
				return
			}
			changes[i] = res.Changes[0]
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}

	maxAge := c.o.DefaultMaxAge
	if o.MaxAgeSet {
		maxAge = o.MaxAge
	}
	commits := make(map[forge.ChangeRef][]forge.Commit, len(refs))
	missing := map[string][]forge.ChangeRef{}
	c.mu.Lock()
	now := c.o.Clock.Now()
	for i, ref := range refs {
		e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]
		if e != nil && e.commits != nil && e.commitsFresh(stampOf(changes[i]), maxAge, now) {
			commits[ref] = e.commits
			continue
		}
		missing[names[i]] = append(missing[names[i]], ref)
	}
	c.mu.Unlock()

	for _, name := range slices.Sorted(maps.Keys(missing)) {
		fetched, err := c.fetchCommits(ctx, name, sortedUniqueRefs(missing[name]))
		if err != nil {
			return nil, err
		}
		maps.Copy(commits, fetched)
	}

	for i, ref := range refs {
		changes[i].Commits = slices.Clone(commits[ref])
	}
	return changes, nil
}

func (e *changeEntry) commitsFresh(stamp convStamp, maxAge time.Duration, now time.Time) bool {
	return maxAge > 0 && !e.commitsAt.IsZero() && e.commitsStamp.equal(stamp) && now.Sub(e.commitsAt) < maxAge
}

// fetchCommits fetches refs from provider name in one call, coalescing
// concurrent callers of the same ref set.
func (c *Cache) fetchCommits(ctx context.Context, name string, refs []forge.ChangeRef) (map[forge.ChangeRef][]forge.Commit, error) {
	c.mu.Lock()
	rl := c.pause(name)
	c.mu.Unlock()
	if rl != nil {
		return nil, rl
	}

	parts := make([]string, len(refs))
	for i, ref := range refs {
		parts[i] = forge.ChangeKey(ref.Repo, ref.Number).String()
	}
	key := "commits:" + name + ":" + strings.Join(parts, ",")
	return flightValue(ctx, c, key, c.o.FetchTimeout, func(fctx context.Context) (map[forge.ChangeRef][]forge.Commit, error) {
		// The stamp and epoch of each entry when the fetch starts: commits are
		// only as fresh as the change state they were requested for.
		type start struct {
			stamp convStamp
			epoch int
		}
		starts := make(map[forge.ChangeRef]start, len(refs))
		c.mu.Lock()
		for _, ref := range refs {
			if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil && e.ok {
				starts[ref] = start{stampOf(e.val), e.commitsEpoch}
			}
		}
		c.mu.Unlock()

		end := c.meter.begin(name, "Commits")
		got, err := c.knownProvider(name).(forge.CommitsProvider).Commits(fctx, refs)
		end()

		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.notePause(name, "Commits", err)
			return nil, err
		}
		now := c.o.Clock.Now()
		out := make(map[forge.ChangeRef][]forge.Commit, len(refs))
		var firstErr error
		for _, ref := range refs {
			k := forge.ChangeKey(ref.Repo, ref.Number)
			r := got[ref]
			if r.Err != nil {
				c.notePause(name, "Commits", r.Err)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", k, r.Err)
				}
				continue
			}
			out[ref] = r.Commits
			s, ok := starts[ref]
			e := c.changes[k]
			if ok && e != nil && e.ok && e.commitsEpoch == s.epoch && stampOf(e.val).equal(s.stamp) {
				e.commits, e.commitsAt, e.commitsStamp = slices.Clone(r.Commits), now, s.stamp
			}
		}
		return out, firstErr
	})
}
