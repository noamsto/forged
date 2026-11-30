package cache

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

// ReadConversations returns the changes of refs in order, each a copy with
// Conversation attached; the cached values never hold one. The changes are
// read through the usual freshness rules of o. A conversation is fetched,
// for all refs that lack a fresh one in a single provider call, when it is
// older than the effective max-age or was fetched for a different head or
// update time of the change. The first failing ref fails the call, an absent
// one with forge.ErrNotFound. A provider without conversations yields
// forge.ErrUnsupported.
func (c *Cache) ReadConversations(ctx context.Context, refs []forge.ChangeRef, o ReadOpts) ([]forge.Change, error) {
	names := make([]string, len(refs))
	for i, ref := range refs {
		name, err := c.provider(forge.ChangeKey(ref.Repo, ref.Number))
		if err != nil {
			return nil, err
		}
		if _, ok := c.knownProvider(name).(forge.ConversationProvider); !ok {
			return nil, fmt.Errorf("%s: conversations: %w", name, forge.ErrUnsupported)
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
	convs := make(map[forge.ChangeRef]forge.Conversation, len(refs))
	missing := map[string][]forge.ChangeRef{}
	c.mu.Lock()
	now := c.o.Clock.Now()
	for i, ref := range refs {
		e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]
		if e != nil && e.conv != nil && e.convFresh(stampOf(changes[i]), maxAge, now) {
			convs[ref] = *e.conv
			continue
		}
		missing[names[i]] = append(missing[names[i]], ref)
	}
	c.mu.Unlock()

	for _, name := range slices.Sorted(maps.Keys(missing)) {
		fetched, err := c.fetchConversations(ctx, name, sortedUniqueRefs(missing[name]))
		if err != nil {
			return nil, err
		}
		maps.Copy(convs, fetched)
	}

	for i, ref := range refs {
		conv := convs[ref]
		changes[i].Conversation = &conv
	}
	return changes, nil
}

func (e *changeEntry) convFresh(stamp convStamp, maxAge time.Duration, now time.Time) bool {
	return maxAge > 0 && !e.convAt.IsZero() && e.convStamp.equal(stamp) && now.Sub(e.convAt) < maxAge
}

// fetchConversations fetches refs from provider name in one call, coalescing
// concurrent callers of the same ref set.
func (c *Cache) fetchConversations(ctx context.Context, name string, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.Conversation, error) {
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
	key := "conversations:" + name + ":" + strings.Join(parts, ",")
	return flightValue(ctx, c, key, c.o.FetchTimeout, func(fctx context.Context) (map[forge.ChangeRef]forge.Conversation, error) {
		// The stamp and epoch of each entry when the fetch starts: a conversation
		// is only as fresh as the change state it was requested for.
		type start struct {
			stamp convStamp
			epoch int
		}
		starts := make(map[forge.ChangeRef]start, len(refs))
		c.mu.Lock()
		for _, ref := range refs {
			if e := c.changes[forge.ChangeKey(ref.Repo, ref.Number)]; e != nil && e.ok {
				starts[ref] = start{stampOf(e.val), e.convEpoch}
			}
		}
		c.mu.Unlock()

		end := c.meter.begin(name, "Conversations")
		got, err := c.knownProvider(name).(forge.ConversationProvider).Conversations(fctx, refs)
		end()

		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.notePause(name, "Conversations", err)
			return nil, err
		}
		now := c.o.Clock.Now()
		out := make(map[forge.ChangeRef]forge.Conversation, len(refs))
		var firstErr error
		for _, ref := range refs {
			k := forge.ChangeKey(ref.Repo, ref.Number)
			r := got[ref]
			if r.Err != nil {
				c.notePause(name, "Conversations", r.Err)
				if firstErr == nil {
					firstErr = fmt.Errorf("%s: %w", k, r.Err)
				}
				continue
			}
			out[ref] = r.Conversation
			s, ok := starts[ref]
			e := c.changes[k]
			if ok && e != nil && e.ok && e.convEpoch == s.epoch && stampOf(e.val).equal(s.stamp) {
				conv := r.Conversation
				e.conv, e.convAt, e.convStamp = &conv, now, s.stamp
			}
		}
		return out, firstErr
	})
}

func sortedUniqueRefs(refs []forge.ChangeRef) []forge.ChangeRef {
	sorted := slices.SortedFunc(slices.Values(refs), func(a, b forge.ChangeRef) int {
		return cmp.Or(cmp.Compare(a.Repo.String(), b.Repo.String()), cmp.Compare(a.Number, b.Number))
	})
	return slices.Compact(sorted)
}

// Viewer returns the login the repo's provider authenticates as. It is fetched
// once per provider for the life of the cache; errors are not remembered.
func (c *Cache) Viewer(ctx context.Context, repo forge.RepoRef) (string, error) {
	name, err := c.provider(forge.ChangeKey(repo, 0))
	if err != nil {
		return "", err
	}
	vp, ok := c.knownProvider(name).(forge.ViewerProvider)
	if !ok {
		return "", fmt.Errorf("%s: viewer: %w", name, forge.ErrUnsupported)
	}
	c.mu.Lock()
	login, ok := c.viewers[name]
	rl := c.pause(name)
	c.mu.Unlock()
	if ok {
		return login, nil
	}
	if rl != nil {
		return "", rl
	}
	return flightValue(ctx, c, "viewer:"+name, c.o.FetchTimeout, func(fctx context.Context) (string, error) {
		// A flight can start after an earlier one has already stored the login.
		c.mu.Lock()
		cached, ok := c.viewers[name]
		c.mu.Unlock()
		if ok {
			return cached, nil
		}
		end := c.meter.begin(name, "Viewer")
		login, err := vp.Viewer(fctx)
		end()

		c.mu.Lock()
		defer c.mu.Unlock()
		if err != nil {
			c.notePause(name, "Viewer", err)
			return "", err
		}
		c.viewers[name] = login
		return login, nil
	})
}
