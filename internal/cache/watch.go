package cache

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/noamsto/forged/forge"
)

// ErrNoTarget is returned by Subscribe when an actions filter selects nothing
// to watch.
var ErrNoTarget = errors.New("cache: filter selects no watchable key")

// liveBuffer is the room a subscriber channel has for live events beyond its replay.
const liveBuffer = 256

// Filter selects the events a subscriber receives. Number 0 means the whole
// repo, empty Types every type; with HasSince, buffered events after Since are
// replayed first. A non-empty Ref or non-zero RunID selects an actions target
// instead of the repo's changes.
type Filter struct {
	Repo     forge.RepoRef
	Number   int
	Ref      string
	RunID    int64
	Types    []forge.EventType
	Since    uint64
	HasSince bool
}

// matches reports whether k is kept leased by the subscription: its change
// keys and, for a whole-repo one, the repo's open list.
func (f Filter) matches(k forge.Key) bool {
	if k.Repo != f.Repo {
		return false
	}
	if f.isActions() {
		return slices.Contains(f.actionKeys(), k)
	}
	switch k.Kind {
	case forge.KindChange:
		return f.Number == 0 || f.Number == k.Number
	case forge.KindRepoOpen:
		return f.Number == 0
	default:
		return false
	}
}

func (f Filter) isActions() bool { return f.Ref != "" || f.RunID != 0 }

// actionKeys is the actions keys an actions target keeps leased; nil for a PR
// target.
func (f Filter) actionKeys() []forge.Key {
	switch {
	case f.RunID != 0:
		return []forge.Key{forge.RunKey(f.Repo, f.RunID)}
	case f.Ref != "":
		var keys []forge.Key
		if f.wantsPrefix("ref_checks.") {
			keys = append(keys, forge.RefChecksKey(f.Repo, f.Ref))
		}
		if branch := forge.NormalizeRef(f.Ref); f.wantsPrefix("run.") && forge.IsBranchName(branch) {
			keys = append(keys, forge.RunsKey(f.Repo, branch))
		}
		return keys
	}
	return nil
}

func (f Filter) matchesEvent(ev forge.ChangeEvent) bool {
	if ev.Repo != f.Repo {
		return false
	}
	var ok bool
	switch {
	case f.RunID != 0:
		ok = ev.RunID == f.RunID && ev.Type == forge.EventRunCompleted
	case f.Ref != "":
		t := string(ev.Type)
		ok = ev.Number == 0 &&
			((strings.HasPrefix(t, "ref_checks.") && ev.Ref == f.Ref) ||
				(strings.HasPrefix(t, "run.") && ev.Ref == forge.NormalizeRef(f.Ref)))
	default:
		ok = ev.Number > 0 && (f.Number == 0 || f.Number == ev.Number)
	}
	return ok && (len(f.Types) == 0 || slices.Contains(f.Types, ev.Type))
}

func (f Filter) key() forge.Key {
	if f.Number > 0 {
		return forge.ChangeKey(f.Repo, f.Number)
	}
	return forge.RepoOpen(f.Repo)
}

type subscriber struct {
	f  Filter
	ch chan forge.ChangeEvent
}

// Subscribe streams the typed events of the changes f selects and keeps them
// leased and hot-polled while subscribed. A subscriber that falls behind has
// its channel closed and should resubscribe with its last seq as Since; cancel
// stops delivery and closes the channel.
func (c *Cache) Subscribe(f Filter) (<-chan forge.ChangeEvent, func(), error) {
	var leased []forge.Key
	var err error
	if f.isActions() {
		pk := forge.RefChecksKey(f.Repo, f.Ref)
		if f.RunID != 0 {
			pk = forge.RunKey(f.Repo, f.RunID)
		}
		if _, _, err = c.actionsProvider(pk); err != nil {
			return nil, nil, err
		}
		if leased = f.actionKeys(); len(leased) == 0 {
			return nil, nil, fmt.Errorf("ref %q with these types: %w", f.Ref, ErrNoTarget)
		}
	} else if _, err = c.provider(f.key()); err != nil {
		return nil, nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if f.isActions() {
		now := c.o.Clock.Now()
		for _, k := range leased {
			c.actionEntry(k).lastRead = now
		}
	} else if k := f.key(); k.IsList() {
		c.listEntry(k)
	} else {
		c.changeEntry(k)
	}
	var replay []forge.ChangeEvent
	if f.HasSince {
		if oldest := c.events.oldestSeq(); f.Since < oldest-1 {
			replay = append(replay, forge.ChangeEvent{Type: forge.EventResync, Seq: oldest - 1})
		}
		replay = append(replay, c.events.since(f.Since, f)...)
	}
	s := &subscriber{f: f, ch: make(chan forge.ChangeEvent, len(replay)+liveBuffer)}
	for _, ev := range replay {
		s.ch <- ev
	}
	c.subs[s] = struct{}{}
	return s.ch, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		now := c.o.Clock.Now()
		for _, k := range leased {
			if e := c.actions[k]; e != nil {
				e.lastRead = now
			}
		}
		if _, ok := c.subs[s]; ok {
			delete(c.subs, s)
			close(s.ch)
		}
	}, nil
}

// watched reports whether a subscriber matches k. Requires c.mu.
func (c *Cache) watched(k forge.Key) bool {
	for s := range c.subs {
		if s.f.matches(k) {
			return true
		}
	}
	return false
}

// subWantsChecks reports whether a subscriber that receives check events
// matches k. Requires c.mu.
func (c *Cache) subWantsChecks(k forge.Key) bool {
	for s := range c.subs {
		if s.f.matches(k) && s.f.wantsChecks() {
			return true
		}
	}
	return false
}

func (f Filter) wantsChecks() bool {
	return len(f.Types) == 0 || slices.ContainsFunc(f.Types, func(t forge.EventType) bool {
		return strings.HasPrefix(string(t), "checks.")
	})
}

func (f Filter) wantsPrefix(p string) bool {
	return len(f.Types) == 0 || slices.ContainsFunc(f.Types, func(t forge.EventType) bool {
		return strings.HasPrefix(string(t), p)
	})
}
