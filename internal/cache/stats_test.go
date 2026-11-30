package cache

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
)

func TestStatsLastRateLimitNamesCallKind(t *testing.T) {
	for _, tc := range []struct {
		method string
		key    forge.Key
	}{
		{"ByBranch", forge.ByBranch(repoA, "feature")},
		{"GetMany", forge.ChangeKey(repoA, 1)},
	} {
		t.Run(tc.method, func(t *testing.T) {
			c, clk, fake := newTestCache(t)
			until := clk.Now().Add(time.Minute)
			fake.SetError(tc.method, &forge.RateLimitError{RetryAfter: until, Kind: forge.RateLimitSecondary, Resource: "graphql"})

			_, err := c.Read(context.Background(), tc.key, ReadOpts{})
			var rl *forge.RateLimitError
			if !errors.As(err, &rl) {
				t.Fatalf("Read err = %v, want RateLimitError", err)
			}
			want := RateLimitEvent{At: clk.Now(), Method: tc.method, Kind: forge.RateLimitSecondary, Resource: "graphql", Until: until}
			if got := c.Stats().LastRateLimit[provKey]; got != want {
				t.Fatalf("LastRateLimit = %+v, want %+v", got, want)
			}
		})
	}
}

func TestStatsLastRateLimitRecordsEveryEvent(t *testing.T) {
	c, clk, _ := newTestCache(t)
	long := clk.Now().Add(time.Hour)
	short := clk.Now().Add(time.Minute)

	c.mu.Lock()
	c.notePause(provKey, "GetMany", &forge.RateLimitError{RetryAfter: long, Kind: forge.RateLimitPrimary, Resource: "graphql"})
	c.notePause(provKey, "Probe", &forge.RateLimitError{RetryAfter: short, Kind: forge.RateLimitSecondary, Resource: "graphql"})
	c.mu.Unlock()

	s := c.Stats()
	if got := s.PausedUntil[provKey]; !got.Equal(long) {
		t.Fatalf("PausedUntil = %v, want %v", got, long)
	}
	want := RateLimitEvent{At: clk.Now(), Method: "Probe", Kind: forge.RateLimitSecondary, Resource: "graphql", Until: short}
	if got := s.LastRateLimit[provKey]; got != want {
		t.Fatalf("LastRateLimit = %+v, want %+v", got, want)
	}
}

type budgetFake struct {
	*forgetest.Fake
	b forge.Budget
}

func (f budgetFake) Budget() (forge.Budget, bool) { return f.b, true }

func TestStatsBudget(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	b := forge.Budget{Resource: "graphql", Limit: 5000, Remaining: 4200, Used: 800, Reset: clk.Now().Add(time.Hour), ObservedAt: clk.Now()}
	o := DefaultOptions()
	o.Clock = clk
	c := New(map[string]forge.Provider{
		provKey:           budgetFake{Fake: forgetest.New(), b: b},
		"github/ghe.test": forgetest.New(),
	}, o)

	s := c.Stats()
	if got := s.Budget[provKey]; got != b {
		t.Fatalf("Budget[%s] = %+v, want %+v", provKey, got, b)
	}
	if got, ok := s.Budget["github/ghe.test"]; ok {
		t.Fatalf("plain Fake has Budget entry %+v", got)
	}
}

func TestStatsListCallsByTrigger(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 1), "feature")})
	k := forge.ByBranch(repoA, "feature")
	key := provKey + ".ByBranch"
	wantList := func(trigger string, want int) {
		t.Helper()
		if got := c.Stats().ListCalls[key+"."+trigger]; got != want {
			t.Fatalf("ListCalls[%s.%s] = %d, want %d", key, trigger, got, want)
		}
	}

	mustRead(t, c, k, ReadOpts{})
	wantList("read", 1)

	clk.Advance(time.Minute)
	mustRead(t, c, k, ReadOpts{})
	simQuiesce(t, c)
	wantList("refresh", 1)

	fake.SetProbe(repoA, false)
	tick(c, clk, c.o.WarmMaxAge+time.Minute)
	wantList("poll", 1)

	mustInvalidate(t, c, k)
	wantList("invalidate", 1)

	sum := 0
	for name, n := range c.Stats().ListCalls {
		if strings.HasPrefix(name, key+".") {
			sum += n
		}
	}
	if got := c.Stats().Calls[key]; got != sum || got != 4 {
		t.Fatalf("Calls[%s] = %d, ListCalls sum = %d, want both 4", key, got, sum)
	}
}
