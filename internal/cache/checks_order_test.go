package cache

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
)

const (
	callListOpen = "ListOpen"
	callChecks   = "GetMany|checks"
)

// gate holds one provider call, answered from the snapshot taken at its
// entry, from entered until release closes.
type gate struct {
	entered chan struct{}
	release chan struct{}
}

// gatedProvider holds the next ListOpen or checks GetMany on a gate queued
// for it with hold; calls with no gate queued pass through.
type gatedProvider struct {
	*forgetest.Fake
	mu    sync.Mutex
	gates map[string][]gate
}

func newGatedCache() (*Cache, *clock.Fake, *forgetest.Fake, *gatedProvider) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	g := &gatedProvider{Fake: forgetest.New(), gates: map[string][]gate{}}
	o := DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	return New(map[string]forge.Provider{provKey: g}, o), clk, g.Fake, g
}

func (g *gatedProvider) hold(call string) gate {
	gt := gate{entered: make(chan struct{}), release: make(chan struct{})}
	g.mu.Lock()
	g.gates[call] = append(g.gates[call], gt)
	g.mu.Unlock()
	return gt
}

func (g *gatedProvider) pass(call string) {
	g.mu.Lock()
	q := g.gates[call]
	if len(q) == 0 {
		g.mu.Unlock()
		return
	}
	gt := q[0]
	g.gates[call] = q[1:]
	g.mu.Unlock()
	close(gt.entered)
	<-gt.release
}

func (g *gatedProvider) GetMany(ctx context.Context, refs []forge.ChangeRef, o forge.FetchOptions) (map[forge.ChangeRef]forge.Fetched, error) {
	got, err := g.Fake.GetMany(ctx, refs, o)
	if o.Checks {
		g.pass(callChecks)
	}
	return got, err
}

func (g *gatedProvider) ListOpen(ctx context.Context, r forge.RepoRef) ([]forge.Change, error) {
	cs, err := g.Fake.ListOpen(ctx, r)
	g.pass(callListOpen)
	return cs, err
}

var checkTypes = []forge.EventType{forge.EventChecksStarted, forge.EventChecksCompleted}

func wantRollup(t *testing.T, out readOutcome, want forge.Rollup) {
	t.Helper()
	if out.err != nil {
		t.Fatalf("checks Read: %v", out.err)
	}
	if ch := out.res.Changes[0].Checks; ch.Omitted || ch.Rollup != want {
		t.Fatalf("checks = %+v, want rollup %s", ch, want)
	}
}

func TestChecksFetchLandsPastLaterLightStore(t *testing.T) {
	k := forge.ChangeKey(repoA, 1)
	branch := forge.ByBranch(repoA, "feat")
	for _, tc := range []struct {
		name   string
		checks forge.Key // read with checks; its fetch is held
		light  forge.Key // read light while the checks fetch is held
	}{
		{"repo-open light", k, forge.RepoOpen(repoA)},
		{"by-branch light", k, branch},
		{"list member checks", branch, forge.RepoOpen(repoA)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, fake, g := newGatedCache()
			ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})
			pending := withRollup(withBranch(withSHA(openChange(repoA, 1), "a"), "feat"), forge.RollupPending)
			fake.SetChanges(repoA, []forge.Change{pending})
			mustRead(t, c, k, checksRead(0))

			fake.SetChanges(repoA, []forge.Change{withRollup(pending, forge.RollupFail)})
			gt := g.hold(callChecks)
			checks := readAsync(c, tc.checks, checksRead(0))
			<-gt.entered
			clk.Advance(time.Second)
			mustRead(t, c, tc.light, maxAge(0))
			close(gt.release)

			wantRollup(t, <-checks, forge.RollupFail)
			wantEventTypes(t, ch, forge.EventChecksCompleted)
			n := fake.Calls("GetMany")
			res := mustRead(t, c, k, checksRead(time.Hour))
			wantCalls(t, fake, "GetMany", n)
			if got := res.Changes[0].Checks.Rollup; got != forge.RollupFail {
				t.Fatalf("follow-up rollup = %s, want fail", got)
			}
		})
	}
}

func TestChecksFetchOlderStartedFinishingLastKeepsNewer(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	a := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, k, checksRead(0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})

	fake.SetChanges(repoA, []forge.Change{withRollup(a, forge.RollupPending)})
	older := g.hold(callChecks)
	read := readAsync(c, k, checksRead(0))
	<-older.entered

	clk.Advance(time.Second)
	fake.SetChanges(repoA, []forge.Change{withRollup(a, forge.RollupFail)})
	newer := g.hold(callChecks)
	inv := make(chan error, 1)
	go func() { inv <- c.Invalidate(context.Background(), k) }()
	<-newer.entered
	close(newer.release)
	if err := <-inv; err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	close(older.release)

	wantRollup(t, <-read, forge.RollupFail)
	wantEventTypes(t, ch, forge.EventChecksCompleted)
}

func TestLightStartedFirstFinishingLastKeepsChecks(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	a := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, k, checksRead(0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})

	fake.SetChanges(repoA, []forge.Change{withRollup(a, forge.RollupFail)})
	gt := g.hold(callListOpen)
	list := readAsync(c, forge.RepoOpen(repoA), maxAge(0))
	<-gt.entered
	clk.Advance(time.Second)
	mustRead(t, c, k, checksRead(0))
	close(gt.release)
	if out := <-list; out.err != nil {
		t.Fatalf("list Read: %v", out.err)
	}

	n := fake.Calls("GetMany")
	res := mustRead(t, c, k, checksRead(time.Hour))
	wantCalls(t, fake, "GetMany", n)
	if got := res.Changes[0].Checks; got.Omitted || got.Rollup != forge.RollupFail {
		t.Fatalf("checks = %+v, want fail kept", got)
	}
	wantEventTypes(t, ch, forge.EventChecksCompleted)
}

func TestChecksOfMovedHeadNeverLandOnNewHead(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	a := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, k, checksRead(0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})

	fake.SetChanges(repoA, []forge.Change{withRollup(a, forge.RollupFail)})
	gt := g.hold(callChecks)
	read := readAsync(c, k, checksRead(0))
	<-gt.entered
	clk.Advance(time.Second)
	b := withRollup(withSHA(openChange(repoA, 1), "b"), forge.RollupPass)
	fake.SetChanges(repoA, []forge.Change{b})
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))
	n := fake.Calls("GetMany")
	close(gt.release)

	out := <-read
	wantRollup(t, out, forge.RollupPass)
	if got := out.res.Changes[0].Head.SHA; got != "b" {
		t.Fatalf("head = %q, want b", got)
	}
	wantCalls(t, fake, "GetMany", n+1)
	wantEventTypes(t, ch, forge.EventChecksCompleted)
}

func TestChecksFetchPastAbsenceEmitsNoStaleTransition(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	a := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, k, checksRead(0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})

	failed := withRollup(a, forge.RollupFail)
	fake.SetChanges(repoA, []forge.Change{failed})
	gt := g.hold(callChecks)
	read := readAsync(c, k, checksRead(0))
	<-gt.entered
	clk.Advance(time.Second)
	fake.SetChanges(repoA, nil)
	mustInvalidate(t, c, k)
	close(gt.release)

	if out := <-read; !errors.Is(out.err, forge.ErrNotFound) {
		t.Fatalf("checks Read err = %v, want ErrNotFound", out.err)
	}
	wantNoEvent(t, ch)

	fake.SetChanges(repoA, []forge.Change{failed})
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))
	res := mustRead(t, c, k, checksRead(0))
	if got := res.Changes[0].Checks.Rollup; got != forge.RollupFail {
		t.Fatalf("rollup = %s, want fail", got)
	}
	wantNoEvent(t, ch)
}

func TestChecksFetchStartedBeforeAbsenceNeverLandsAfterReappearance(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	a := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, k, checksRead(0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: checkTypes})

	fake.SetChanges(repoA, []forge.Change{withRollup(a, forge.RollupFail)})
	gt := g.hold(callChecks)
	read := readAsync(c, k, checksRead(0))
	<-gt.entered
	clk.Advance(time.Second)
	fake.SetChanges(repoA, nil)
	mustInvalidate(t, c, k)
	clk.Advance(time.Second)
	fake.SetChanges(repoA, []forge.Change{a})
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))
	n := fake.Calls("GetMany")
	close(gt.release)
	out := <-read
	wantRollup(t, out, forge.RollupPass)
	wantCalls(t, fake, "GetMany", n+1)
	wantNoEvent(t, ch)
}

// setQuietLevel sets k's quiet level to q and returns the level it replaced.
func setQuietLevel(t *testing.T, c *Cache, k forge.Key, q int) int {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.changes[k]
	if e == nil {
		t.Fatalf("no entry for %s", k)
	}
	old := e.q
	e.q = q
	return old
}

func TestLateChecksTransitionResetsQuietLevel(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	k := forge.ChangeKey(repoA, 1)
	branch := forge.ByBranch(repoA, "feat")
	pending := withRollup(withBranch(withSHA(openChange(repoA, 1), "a"), "feat"), forge.RollupPending)
	fake.SetChanges(repoA, []forge.Change{pending})
	mustRead(t, c, k, checksRead(0))

	fake.SetChanges(repoA, []forge.Change{withRollup(pending, forge.RollupFail)})
	gt := g.hold(callChecks)
	checks := readAsync(c, k, checksRead(0))
	<-gt.entered
	clk.Advance(time.Second)
	mustRead(t, c, branch, maxAge(0))
	setQuietLevel(t, c, k, 3)
	close(gt.release)
	wantRollup(t, <-checks, forge.RollupFail)

	if q := setQuietLevel(t, c, k, 0); q != 0 {
		t.Fatalf("quiet level = %d after a late checks transition, want 0", q)
	}
}

func TestChecksFetchStartedBeforeListInvalidateNeverServed(t *testing.T) {
	for _, tc := range []struct {
		name string
		list forge.Key
	}{
		{"repo-open", forge.RepoOpen(repoA)},
		{"by-branch", forge.ByBranch(repoA, "feat")},
		{"query", forge.Query("github", "q", 10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, fake, g := newGatedCache()
			k := forge.ChangeKey(repoA, 1)
			pending := withRollup(withBranch(withSHA(openChange(repoA, 1), "a"), "feat"), forge.RollupPending)
			fake.SetChanges(repoA, []forge.Change{pending})
			fake.SetSearch("q", []forge.Change{pending})
			mustRead(t, c, k, checksRead(0))
			mustRead(t, c, tc.list, ReadOpts{}) // Invalidate touches only the members a list holds

			gt := g.hold(callChecks)
			read := readAsync(c, k, checksRead(0))
			<-gt.entered
			clk.Advance(time.Second)
			failed := withRollup(pending, forge.RollupFail)
			fake.SetChanges(repoA, []forge.Change{failed})
			fake.SetSearch("q", []forge.Change{failed})
			mustInvalidate(t, c, tc.list)
			n := fake.Calls("GetMany")
			close(gt.release)

			wantRollup(t, <-read, forge.RollupFail)
			res := mustRead(t, c, k, checksRead(time.Hour))
			if got := res.Changes[0].Checks.Rollup; got != forge.RollupFail {
				t.Fatalf("follow-up rollup = %s, want fail", got)
			}
			wantChecksFetch(t, fake, n)
		})
	}
}
