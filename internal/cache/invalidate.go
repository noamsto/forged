package cache

import (
	"context"
	"time"

	"github.com/noamsto/forged/forge"
)

// Invalidate refetches k now, even when fresh, and returns once the result is
// stored. Invalidating a change marks it hot for HotHold and its cached
// conversation and commits stale. Invalidating a repo-open list marks the
// cached conversation and commits of every change in the repo stale, any other
// list does so for the changes it holds, and a by-branch list also for every
// cached change whose head is that branch. A list also stales those changes'
// checks, as its light refetch carries them.
func (c *Cache) Invalidate(ctx context.Context, k forge.Key) error {
	if k.IsActions() {
		return c.invalidateAction(ctx, k)
	}
	name, err := c.provider(k)
	if err != nil {
		return err
	}
	c.mu.Lock()
	if rl := c.pause(name); rl != nil {
		c.mu.Unlock()
		return rl
	}
	now := c.o.Clock.Now()
	c.touch(k, false, false)
	if k.IsList() {
		c.listEntry(k).q = 0
	}
	switch {
	case !k.IsList():
		e := c.changeEntry(k)
		e.q = 0
		e.hotUntil = now.Add(c.o.HotHold)
		e.staleConv()
		e.staleCommits()
	case k.Kind == forge.KindRepoOpen:
		for ck, e := range c.changes {
			if ck.Repo == k.Repo {
				e.fetchedAt = time.Time{}
				e.staleChecks(now)
				e.staleConv()
				e.staleCommits()
			}
		}
	default:
		if l := c.lists[k]; l != nil {
			if k.Kind == forge.KindByBranch {
				l.dormant, l.emptyStreak = false, 0
			}
			for _, ref := range l.refs {
				if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil {
					e.staleChecks(now)
					e.staleConv()
					e.staleCommits()
				}
			}
		}
		if k.Kind == forge.KindByBranch {
			for ck, e := range c.changes {
				if ck.Repo == k.Repo && e.val.Head.Ref == k.Branch {
					e.staleConv()
					e.staleCommits()
				}
			}
		}
	}
	checks := !k.IsList() && c.checksWanted(now, k, c.checksMembers(now))
	c.mu.Unlock()

	return c.flight(ctx, viewKey("invalidate:"+k.String(), checks), c.fetchTimeout(k), func(fctx context.Context) error {
		if k.IsList() {
			return c.fetchList(fctx, name, k, "invalidate")
		}
		return c.fetchChanges(name, []forge.ChangeRef{{Repo: k.Repo, Number: k.Number}})
	})
}
