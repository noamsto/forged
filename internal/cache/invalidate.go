package cache

import (
	"context"
	"time"

	"github.com/noamsto/forged/forge"
)

// Invalidate refetches k now, even when fresh, and returns once the result is
// stored. Invalidating a change marks it hot for HotHold and its cached
// conversation stale. Invalidating a repo-open list marks the cached
// conversation of every change in the repo stale, and a by-branch list does so
// for the changes it holds and every cached change whose head is that branch.
func (c *Cache) Invalidate(ctx context.Context, k forge.Key) error {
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
	c.touch(k, false)
	switch {
	case !k.IsList():
		e := c.changeEntry(k)
		e.hotUntil = now.Add(c.o.HotHold)
		e.staleConv()
	case k.Kind == forge.KindRepoOpen:
		for ck, e := range c.changes {
			if ck.Repo == k.Repo {
				e.fetchedAt = time.Time{}
				e.staleConv()
			}
		}
	case k.Kind == forge.KindByBranch:
		if l := c.lists[k]; l != nil {
			for _, ref := range l.refs {
				if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil {
					e.staleConv()
				}
			}
		}
		for ck, e := range c.changes {
			if ck.Repo == k.Repo && e.val.Head.Ref == k.Branch {
				e.staleConv()
			}
		}
	}
	c.mu.Unlock()

	return c.flight(ctx, "invalidate:"+k.String(), c.fetchTimeout(k), func(fctx context.Context) error {
		if k.IsList() {
			return c.fetchList(fctx, name, k)
		}
		return c.fetchChanges(name, []forge.ChangeRef{{Repo: k.Repo, Number: k.Number}})
	})
}
