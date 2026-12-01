package cache

import (
	"maps"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

// RateLimitEvent is the latest rate limit a provider hit.
type RateLimitEvent struct {
	At       time.Time
	Method   string
	Kind     forge.RateLimitKind
	Resource string
	Until    time.Time
}

type Stats struct {
	Keys          int // change, list and actions entries
	Hot           int
	Warm          int
	Cold          int
	Inflight      int                       // upstream calls in progress
	BatchPending  int                       // change refs queued and not yet sent upstream
	Calls         map[string]int            // upstream calls by "<provider key>.<Method>"
	PausedUntil   map[string]time.Time      // rate-limited providers by key
	Budget        map[string]forge.Budget   // latest rate-limit budget by provider key
	RESTBudget    map[string]forge.Budget   // latest REST rate-limit budget by provider key
	LastRateLimit map[string]RateLimitEvent // latest rate limit hit by provider key
	ListCalls     map[string]int            // list fetches by "<provider key>.<Method>.<trigger>"
}

type meter struct {
	mu       sync.Mutex
	inflight int
	calls    map[string]int
	lists    map[string]int
}

// beginList is begin for a list fetch, also counted by what triggered it.
func (m *meter) beginList(provider, method, trigger string) func() {
	end := m.begin(provider, method)
	m.mu.Lock()
	m.lists[provider+"."+method+"."+trigger]++
	m.mu.Unlock()
	return end
}

// begin records an upstream call and returns the function that ends it.
func (m *meter) begin(provider, method string) func() {
	m.mu.Lock()
	m.inflight++
	m.calls[provider+"."+method]++
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.inflight--
		m.mu.Unlock()
	}
}

func (c *Cache) Stats() Stats {
	s := Stats{PausedUntil: map[string]time.Time{}, Budget: map[string]forge.Budget{}, RESTBudget: map[string]forge.Budget{}}
	c.mu.Lock()
	now := c.o.Clock.Now()
	members, checksMembers := c.leasedMembers(now), c.checksMembers(now)
	s.Keys = len(c.changes) + len(c.lists) + len(c.actions)
	for k, e := range c.changes {
		switch c.changeTier(now, k, e, members, checksMembers) {
		case tierHot:
			s.Hot++
		case tierWarm:
			s.Warm++
		default:
			s.Cold++
		}
	}
	for _, e := range c.lists {
		if c.leased(now, e.lastRead) && !e.dormant {
			s.Warm++
		} else {
			s.Cold++
		}
	}
	for k := range c.actions {
		if c.watched(k) {
			s.Hot++
		} else {
			s.Cold++
		}
	}
	for name := range c.paused {
		if rl := c.pause(name); rl != nil {
			s.PausedUntil[name] = rl.RetryAfter
		}
	}
	s.LastRateLimit = maps.Clone(c.lastLimit)
	c.mu.Unlock()

	for name, p := range c.providers {
		if bp, ok := p.(forge.BudgetProvider); ok {
			if b, ok := bp.Budget(); ok {
				s.Budget[name] = b
			}
		}
		if bp, ok := p.(forge.RESTBudgetProvider); ok {
			if b, ok := bp.RESTBudget(); ok {
				s.RESTBudget[name] = b
			}
		}
	}

	c.meter.mu.Lock()
	s.Inflight = c.meter.inflight
	s.Calls = make(map[string]int, len(c.meter.calls))
	maps.Copy(s.Calls, c.meter.calls)
	s.ListCalls = maps.Clone(c.meter.lists)
	c.meter.mu.Unlock()
	for _, b := range c.batchers {
		s.BatchPending += b.pendingRefs()
	}
	return s
}
