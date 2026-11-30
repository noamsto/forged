package cache

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
)

var upstreamMethods = []string{"ListOpen", "Get", "GetMany", "ByBranch", "Search", "Probe"}

func totalCalls(f *forgetest.Fake) int {
	n := 0
	for _, m := range upstreamMethods {
		n += f.Calls(m)
	}
	return n
}

func withLease(d time.Duration) func(*Options) {
	return func(o *Options) { o.LeaseTTL = d }
}

func withEvict(d time.Duration) func(*Options) {
	return func(o *Options) { o.EvictAfter = d }
}

func pendingChange(r forge.RepoRef, n int) forge.Change {
	return withRollup(openChange(r, n), forge.RollupPending)
}

func tick(c *Cache, clk interface{ Advance(time.Duration) }, d time.Duration) {
	clk.Advance(d)
	c.Tick(context.Background())
}

func byNumber(t *testing.T, res Result, n int) forge.Change {
	t.Helper()
	for _, ch := range res.Changes {
		if ch.Number == n {
			return ch
		}
	}
	t.Fatalf("change #%d not in result %+v", n, res.Changes)
	return forge.Change{}
}

func TestSchedLeaseLapseStopsPolling(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
	wantCalls(t, fake, "GetMany", 1)

	tick(c, clk, DefaultOptions().LeaseTTL+time.Second)
	if got := totalCalls(fake); got != 1 {
		t.Fatalf("upstream calls = %d after lease lapse, want 1", got)
	}
}

func TestSchedTierStats(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1), openChange(repoA, 2)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
	mustRead(t, c, forge.ChangeKey(repoA, 2), ReadOpts{})

	c.Tick(context.Background())
	if s := c.Stats(); s.Hot != 1 || s.Warm != 1 || s.Cold != 0 || s.Keys != 2 {
		t.Fatalf("stats = %+v, want hot 1 warm 1 cold 0 keys 2", s)
	}

	tick(c, clk, DefaultOptions().LeaseTTL+time.Second)
	if s := c.Stats(); s.Hot != 0 || s.Warm != 0 || s.Cold != 2 || s.Keys != 2 {
		t.Fatalf("stats after lapse = %+v, want cold 2 keys 2", s)
	}
}

func TestSchedHotPendingRefetchesAtHotInterval(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})

	tick(c, clk, 24*time.Second)
	wantCalls(t, fake, "GetMany", 1)

	tick(c, clk, time.Second)
	wantCalls(t, fake, "GetMany", 2)
}

func TestSchedHotChangesShareOneGetMany(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1), pendingChange(repoA, 2)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
	mustRead(t, c, forge.ChangeKey(repoA, 2), ReadOpts{Checks: true})
	wantCalls(t, fake, "GetMany", 2)

	tick(c, clk, 25*time.Second)
	wantCalls(t, fake, "GetMany", 3)
	refs := fake.GetManyRefs()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}, {Repo: repoA, Number: 2}}
	if got := refs[len(refs)-1]; !slices.Equal(got, want) {
		t.Fatalf("last GetMany refs = %v, want %v", got, want)
	}
}

func TestSchedHotMergeableUnknown(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ch := openChange(repoA, 1)
	ch.Mergeable = forge.MergeableUnknown
	fake.SetChanges(repoA, []forge.Change{ch})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})

	tick(c, clk, 25*time.Second)
	wantCalls(t, fake, "GetMany", 2)
}

func TestSchedHotFocusRead(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1), openChange(repoA, 2)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Focus: true})
	mustRead(t, c, forge.ChangeKey(repoA, 2), ReadOpts{})
	wantCalls(t, fake, "GetMany", 2)

	tick(c, clk, 25*time.Second)
	wantCalls(t, fake, "GetMany", 3)
	refs := fake.GetManyRefs()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}}
	if got := refs[len(refs)-1]; !slices.Equal(got, want) {
		t.Fatalf("last GetMany refs = %v, want only the focused change %v", got, want)
	}
}

func TestSchedWarmProbeUnchangedRevalidates(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	wantCalls(t, fake, "ListOpen", 1)
	probes, getMany := fake.Calls("Probe"), fake.Calls("GetMany")

	fake.SetProbe(repoA, false)
	tick(c, clk, 2*time.Minute)
	if got := fake.Calls("Probe") - probes; got != 1 {
		t.Fatalf("probes = %d, want 1", got)
	}
	wantCalls(t, fake, "ListOpen", 1)
	wantCalls(t, fake, "GetMany", getMany)

	res := mustRead(t, c, forge.RepoOpen(repoA), maxAge(30*time.Second))
	wantCalls(t, fake, "ListOpen", 1)
	wantCalls(t, fake, "GetMany", getMany)
	if !res.FetchedAt.Equal(clk.Now()) {
		t.Fatalf("FetchedAt = %v, want revalidation time %v", res.FetchedAt, clk.Now())
	}
}

func TestSchedWarmProbeChangedRefetchesList(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})

	fake.SetChanges(repoA, []forge.Change{withTitle(openChange(repoA, 1), "new")})
	fake.SetProbe(repoA, true)
	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "ListOpen", 2)

	res := mustRead(t, c, forge.RepoOpen(repoA), maxAge(30*time.Second))
	wantCalls(t, fake, "ListOpen", 2)
	if got := byNumber(t, res, 1).Title; got != "new" {
		t.Fatalf("title = %q, want new", got)
	}
}

func TestSchedOneProbePerRepoPerTick(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 1), "x")})
	fake.SetChanges(repoB, []forge.Change{openChange(repoB, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	mustRead(t, c, forge.ByBranch(repoA, "x"), ReadOpts{})
	mustRead(t, c, forge.ChangeKey(repoB, 1), ReadOpts{})
	probes := fake.Calls("Probe")

	tick(c, clk, 2*time.Minute)
	if got := fake.Calls("Probe") - probes; got != 2 {
		t.Fatalf("probes = %d, want 2 (one per repo)", got)
	}
}

func TestSchedWarmMaxAgeForcesRefetch(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	fake.SetProbe(repoA, false)

	for range 4 {
		tick(c, clk, 2*time.Minute)
	}
	wantCalls(t, fake, "ListOpen", 1)

	fake.SetChanges(repoA, []forge.Change{withTitle(openChange(repoA, 1), "hidden")})
	tick(c, clk, 2*time.Minute)
	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "ListOpen", 2)
	res := mustRead(t, c, forge.RepoOpen(repoA), maxAge(30*time.Second))
	if got := byNumber(t, res, 1).Title; got != "hidden" {
		t.Fatalf("title = %q, want hidden", got)
	}
}

func TestSchedRepoOpenPendingMemberRefetchedWithoutProbeChange(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1), openChange(repoA, 2)})
	t0 := clk.Now()
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{Checks: true})
	wantCalls(t, fake, "ListOpen", 1)
	getMany := fake.Calls("GetMany")

	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1), openChange(repoA, 2)})
	fake.SetProbe(repoA, false)
	tick(c, clk, 25*time.Second)
	wantCalls(t, fake, "GetMany", getMany+1)
	wantCalls(t, fake, "ListOpen", 1)
	refs := fake.GetManyRefs()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}}
	if got := refs[len(refs)-1]; !slices.Equal(got, want) {
		t.Fatalf("last GetMany refs = %v, want %v", got, want)
	}

	res := mustRead(t, c, forge.RepoOpen(repoA), maxAge(30*time.Second))
	wantCalls(t, fake, "GetMany", getMany+1)
	wantCalls(t, fake, "ListOpen", 1)
	if got := byNumber(t, res, 1).Checks.Rollup; got != forge.RollupPass {
		t.Fatalf("rollup = %q, want pass", got)
	}
	if !res.FetchedAt.Equal(t0) {
		t.Fatalf("FetchedAt = %v, want oldest part %v", res.FetchedAt, t0)
	}
}

func TestSchedBackoffDoublesToCapAndResets(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(24*time.Hour), withEvict(48*time.Hour))
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
	fake.FailAll(errors.New("boom"))

	calls := fake.Calls("GetMany")
	for _, iv := range []time.Duration{
		25 * time.Second, 50 * time.Second, 100 * time.Second, 200 * time.Second,
		400 * time.Second, 10 * time.Minute, 10 * time.Minute,
	} {
		tick(c, clk, iv-time.Second)
		wantCalls(t, fake, "GetMany", calls)
		tick(c, clk, time.Second)
		calls++
		wantCalls(t, fake, "GetMany", calls)
	}

	fake.FailAll(nil)
	tick(c, clk, 10*time.Minute)
	calls++
	wantCalls(t, fake, "GetMany", calls)

	tick(c, clk, 25*time.Second)
	calls++
	wantCalls(t, fake, "GetMany", calls)
}

func TestSchedRateLimitPausesProvider(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{Checks: true})

	clk.Advance(25 * time.Second)
	retryAfter := clk.Now().Add(3 * time.Minute)
	fake.SetError("GetMany", &forge.RateLimitError{RetryAfter: retryAfter})
	c.Tick(context.Background())
	wantCalls(t, fake, "GetMany", 2)
	paused := totalCalls(fake)

	tick(c, clk, time.Minute)
	if got := totalCalls(fake); got != paused {
		t.Fatalf("calls while rate limited = %d, want %d", got, paused)
	}
	var rl *forge.RateLimitError
	if _, err := c.Read(context.Background(), k, maxAge(0)); !errors.As(err, &rl) {
		t.Fatalf("stale Read err = %v, want RateLimitError", err)
	}
	if got := totalCalls(fake); got != paused {
		t.Fatalf("calls from stale Read = %d, want %d", got, paused)
	}

	fake.SetError("GetMany", nil)
	clk.Advance(retryAfter.Sub(clk.Now()) + time.Second)
	mustRead(t, c, k, ReadOpts{})
	waitCalls(t, fake, "GetMany", 3)
	tick(c, clk, 25*time.Second)
	wantCalls(t, fake, "GetMany", 4)
}

func TestSchedPerRefRateLimitPausesProvider(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	fake.SetChanges(repoB, []forge.Change{pendingChange(repoB, 1)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
	kb := forge.ChangeKey(repoB, 1)
	mustRead(t, c, kb, ReadOpts{Checks: true})
	wantCalls(t, fake, "GetMany", 2)

	clk.Advance(25 * time.Second)
	fake.FailRepo(repoA, &forge.RateLimitError{RetryAfter: clk.Now().Add(3 * time.Minute)})
	c.Tick(context.Background())
	wantCalls(t, fake, "GetMany", 3)
	paused := totalCalls(fake)

	tick(c, clk, time.Minute)
	if got := totalCalls(fake); got != paused {
		t.Fatalf("calls while rate limited = %d, want %d (repo B is paused too)", got, paused)
	}
	var rl *forge.RateLimitError
	if _, err := c.Read(context.Background(), kb, maxAge(0)); !errors.As(err, &rl) {
		t.Fatalf("stale Read err = %v, want RateLimitError", err)
	}
	if got := totalCalls(fake); got != paused {
		t.Fatalf("calls from stale Read = %d, want %d", got, paused)
	}
	// A default read serves stale during the pause for the key that saw the
	// 429 and for one that did not.
	for _, k := range []forge.Key{forge.ChangeKey(repoA, 1), kb} {
		if _, err := c.Read(context.Background(), k, ReadOpts{}); err != nil {
			t.Fatalf("default Read of %s during pause err = %v, want stale value", k, err)
		}
	}
	if got := totalCalls(fake); got != paused {
		t.Fatalf("calls from default Reads = %d, want %d", got, paused)
	}
}

func TestSchedEvictsEntriesUnreadForEvictAfter(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1), openChange(repoA, 2)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	clk.Advance(30 * time.Minute)
	mustRead(t, c, forge.ChangeKey(repoA, 2), ReadOpts{})
	c.Tick(context.Background())
	if got := c.Stats().Keys; got != 2 {
		t.Fatalf("keys = %d, want 2", got)
	}

	tick(c, clk, 31*time.Minute)
	if got := c.Stats().Keys; got != 1 {
		t.Fatalf("keys = %d after eviction, want 1", got)
	}
}

func TestSchedQueryRefetchesEveryWarmInterval(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetSearch("q", []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.Query("github", "q", 10), ReadOpts{})
	wantCalls(t, fake, "Search", 1)

	tick(c, clk, 2*time.Minute-time.Second)
	wantCalls(t, fake, "Search", 1)
	tick(c, clk, time.Second)
	wantCalls(t, fake, "Search", 2)
	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "Search", 2)
	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "Search", 3)
}

func TestSchedTerminalChangePolledAfterTerminalTTL(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(3*time.Hour), withEvict(6*time.Hour))
	fake.SetChanges(repoA, []forge.Change{withState(openChange(repoA, 1), forge.StateMerged)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	wantCalls(t, fake, "GetMany", 1)

	tick(c, clk, 59*time.Minute+59*time.Second)
	wantCalls(t, fake, "GetMany", 1)
	tick(c, clk, time.Second)
	wantCalls(t, fake, "GetMany", 2)
}

func TestSchedProbeRateLimitPausesUntilRetryAfter(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	t0 := clk.Now()
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 1), "b1")})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	mustRead(t, c, forge.ByBranch(repoA, "b1"), ReadOpts{})
	fake.SetProbe(repoA, true)

	clk.Advance(2 * time.Minute)
	until := t0.Add(5 * time.Minute)
	fake.SetError("Probe", &forge.RateLimitError{RetryAfter: until})
	c.Tick(context.Background())
	wantCalls(t, fake, "Probe", 1)
	paused := totalCalls(fake)

	for range 2 {
		tick(c, clk, time.Minute)
		if got := totalCalls(fake); got != paused {
			t.Fatalf("calls at %v = %d, want %d while paused", clk.Now().Sub(t0), got, paused)
		}
	}
	if got := c.Stats().PausedUntil[provKey]; !got.Equal(until) {
		t.Fatalf("PausedUntil = %v, want %v", got, until)
	}

	fake.SetError("Probe", nil)
	tick(c, clk, time.Minute)
	tick(c, clk, time.Minute)
	tick(c, clk, time.Minute)
	wantCalls(t, fake, "Probe", 2)
}

func mergedOn(n int, branch string) forge.Change {
	return withBranch(withState(openChange(repoA, n), forge.StateMerged), branch)
}

func TestSchedTerminalByBranchGoesDormant(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{
		withBranch(openChange(repoA, 1), "b1"),
		mergedOn(41, "m"),
		withBranch(withState(openChange(repoA, 42), forge.StateClosed), "c"),
	})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	mustRead(t, c, forge.ByBranch(repoA, "m"), ReadOpts{})
	mustRead(t, c, forge.ByBranch(repoA, "c"), ReadOpts{})
	fake.SetProbe(repoA, true)

	for range 5 {
		tick(c, clk, 2*time.Minute)
	}
	wantCalls(t, fake, "ByBranch", 2)
	if got := fake.Calls("ListOpen"); got <= 1 {
		t.Fatalf("ListOpen calls = %d, want the repo-open list still polled", got)
	}
	if s := c.Stats(); s.Warm != 2 || s.Cold != 4 {
		t.Fatalf("stats = %+v, want warm 2 cold 4", s)
	}
}

func TestSchedEmptyByBranchDormantAfterDeadAfter(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 1), "b1")})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	mustRead(t, c, forge.ByBranch(repoA, "none"), ReadOpts{})
	fake.SetProbe(repoA, true)

	for range 15 {
		tick(c, clk, 2*time.Minute)
	}
	wantCalls(t, fake, "ByBranch", DefaultOptions().DeadAfter)
}

// dormantBranch reads an empty by-branch key alone and ticks until it has
// gone dormant after DeadAfter fetches.
func dormantBranch(t *testing.T, opts ...func(*Options)) (*Cache, *clock.Fake, *forgetest.Fake, forge.Key) {
	t.Helper()
	c, clk, fake := newTestCache(t, append([]func(*Options){withLease(time.Hour)}, opts...)...)
	k := forge.ByBranch(repoA, "none")
	mustRead(t, c, k, ReadOpts{})
	fake.SetProbe(repoA, true)
	for range 6 {
		tick(c, clk, time.Minute)
	}
	wantCalls(t, fake, "ByBranch", DefaultOptions().DeadAfter)
	return c, clk, fake, k
}

func ticksFor(c *Cache, clk *clock.Fake, step, total time.Duration) {
	for range int(total / step) {
		tick(c, clk, step)
	}
}

func TestSchedDormantReheatsOnLapsedLeaseRead(t *testing.T) {
	c, clk, fake := newTestCache(t)
	k := forge.ByBranch(repoA, "none")
	mustRead(t, c, k, ReadOpts{})
	fake.SetProbe(repoA, true)

	ticksFor(c, clk, time.Minute, 5*time.Minute)
	mustRead(t, c, k, maxAge(time.Hour))
	ticksFor(c, clk, time.Minute, 4*time.Minute)
	wantCalls(t, fake, "ByBranch", 3)

	clk.Advance(12 * time.Minute)
	mustRead(t, c, k, ReadOpts{})
	n := fake.Calls("ByBranch")
	if n != 4 {
		t.Fatalf("ByBranch calls = %d after lapsed read, want 4", n)
	}
	ticksFor(c, clk, time.Minute, 10*time.Minute)
	if got := fake.Calls("ByBranch"); got <= n {
		t.Fatalf("ByBranch calls = %d, want more than %d after re-heat", got, n)
	}
}

func TestSchedDormantReheatsOnFocusRead(t *testing.T) {
	c, clk, fake, k := dormantBranch(t)
	mustRead(t, c, k, ReadOpts{Focus: true, MaxAge: time.Hour, MaxAgeSet: true})
	n := fake.Calls("ByBranch")
	ticksFor(c, clk, time.Minute, 10*time.Minute)
	if got := fake.Calls("ByBranch"); got <= n {
		t.Fatalf("ByBranch calls = %d, want more than %d after focus read", got, n)
	}
}

func TestSchedDormantClearsWhenOpenPRAppears(t *testing.T) {
	c, clk, fake, k := dormantBranch(t)
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 2), "none")})
	mustRead(t, c, k, maxAge(0))
	n := fake.Calls("ByBranch")
	ticksFor(c, clk, time.Minute, 10*time.Minute)
	if got := fake.Calls("ByBranch"); got <= n {
		t.Fatalf("ByBranch calls = %d, want more than %d once a PR is open", got, n)
	}
}

// listOpenGaps ticks every minute for total and returns the minutes between
// successive ListOpen calls, starting from the last call before it began.
func listOpenGaps(c *Cache, clk *clock.Fake, fake *forgetest.Fake, total time.Duration, at func(minute int)) []int {
	var gaps []int
	last, calls := 0, fake.Calls("ListOpen")
	for m := 1; m <= int(total/time.Minute); m++ {
		tick(c, clk, time.Minute)
		if got := fake.Calls("ListOpen"); got > calls {
			gaps = append(gaps, m-last)
			last, calls = m, got
			if at != nil {
				at(m)
			}
		}
	}
	return gaps
}

func TestSchedQuietBackoffWidensWarmInterval(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	fake.SetProbe(repoA, true)

	gaps := listOpenGaps(c, clk, fake, 40*time.Minute, nil)
	if want := []int{2, 4, 8, 10, 10}; !slices.Equal(gaps, want) {
		t.Fatalf("ListOpen gaps = %v minutes, want %v", gaps, want)
	}
}

func TestSchedQuietBackoffResetsOnChange(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	fake.SetProbe(repoA, true)

	fetches := 0
	gaps := listOpenGaps(c, clk, fake, 26*time.Minute, func(int) {
		if fetches++; fetches == 3 {
			ch := withTitle(openChange(repoA, 1), "new")
			ch.UpdatedAt = clk.Now() // an edit bumps UpdatedAt; Diff has no title event
			fake.SetChanges(repoA, []forge.Change{ch})
		}
		if fetches == 4 {
			res := mustRead(t, c, forge.RepoOpen(repoA), maxAge(time.Hour))
			if got := byNumber(t, res, 1).Title; got != "new" {
				t.Fatalf("title = %q after refetch, want new", got)
			}
		}
	})
	if want := []int{2, 4, 8, 10, 2}; !slices.Equal(gaps, want) {
		t.Fatalf("ListOpen gaps = %v minutes, want %v", gaps, want)
	}
}

func TestSchedProbeChangedRefetchesOnlyDueMembers(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{withBranch(openChange(repoA, 1), "b1")})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{})
	clk.Advance(time.Minute)
	mustRead(t, c, forge.ByBranch(repoA, "b1"), ReadOpts{})
	fake.SetProbe(repoA, true)

	tick(c, clk, time.Minute)
	wantCalls(t, fake, "ListOpen", 2)
	wantCalls(t, fake, "ByBranch", 1)

	tick(c, clk, time.Minute)
	wantCalls(t, fake, "ListOpen", 2)
	wantCalls(t, fake, "ByBranch", 2)
}

func TestSchedLightKeyPolledLight(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	fake.SetProbe(repoA, true)

	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "GetMany", 2)
	for i, o := range fake.GetManyOptions() {
		if o.Checks {
			t.Fatalf("GetMany %d options = %+v, want light", i, o)
		}
	}
}

func TestSchedChecksWantedMemberNotSkippedByListRefetch(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	mustRead(t, c, forge.RepoOpen(repoA), ReadOpts{Checks: true})
	getMany := fake.Calls("GetMany")
	fake.SetProbe(repoA, true)

	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "ListOpen", 2)
	refs, opts := fake.GetManyRefs(), fake.GetManyOptions()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}}
	for i := getMany; i < len(refs); i++ {
		if opts[i].Checks && slices.Equal(refs[i], want) {
			return
		}
	}
	t.Fatalf("GetMany calls after tick = %v %v, want a checks fetch of #1", refs[getMany:], opts[getMany:])
}

func TestSchedPendingIsHotOnlyWhileChecksWanted(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{pendingChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{Checks: true})
	if s := c.Stats(); s.Hot != 1 {
		t.Fatalf("stats = %+v, want hot 1 while checks wanted", s)
	}

	clk.Advance(DefaultOptions().LeaseTTL + time.Second)
	mustRead(t, c, k, maxAge(time.Hour))
	if s := c.Stats(); s.Hot != 0 || s.Warm != 1 {
		t.Fatalf("stats = %+v, want hot 0 warm 1 once checks lapsed", s)
	}
}

func TestSchedProbeUnchangedRevalidatesChecks(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{Checks: true})
	fake.SetProbe(repoA, false)

	tick(c, clk, 2*time.Minute)
	wantCalls(t, fake, "Probe", 1)
	mustRead(t, c, k, checksRead(30*time.Second))
	c.mu.Lock()
	refreshing := len(c.refreshing)
	c.mu.Unlock()
	if refreshing != 0 {
		t.Fatalf("background refreshes = %d, want 0 (checks revalidated)", refreshing)
	}
	wantCalls(t, fake, "GetMany", 1)
}

func TestSchedSubscriberTypesDecideChecksView(t *testing.T) {
	for _, types := range [][]forge.EventType{nil, {forge.EventChecksCompleted}} {
		t.Run(fmt.Sprint(types), func(t *testing.T) {
			c, clk, fake := newTestCache(t)
			ch := openChange(repoA, 1)
			ch.Mergeable = forge.MergeableUnknown
			fake.SetChanges(repoA, []forge.Change{ch})
			mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})

			_, cancel := mustSubscribe(t, c, Filter{Repo: repoA, Number: 1, Types: []forge.EventType{forge.EventStateChanged}})
			tick(c, clk, DefaultOptions().HotInterval)
			tick(c, clk, DefaultOptions().HotInterval)
			opts := fake.GetManyOptions()
			if len(opts) < 3 {
				t.Fatalf("GetMany options = %v, want scheduled refetches", opts)
			}
			for i, o := range opts {
				if o.Checks {
					t.Fatalf("GetMany %d options = %+v, want light for a state-only subscriber", i, o)
				}
			}
			cancel()

			mustSubscribe(t, c, Filter{Repo: repoA, Number: 1, Types: types})
			n := len(opts)
			tick(c, clk, DefaultOptions().HotInterval)
			opts = fake.GetManyOptions()
			if len(opts) <= n || !opts[n].Checks {
				t.Fatalf("GetMany options after checks subscriber = %v, want checks", opts[n:])
			}
		})
	}
}

func TestSchedKeepsChecksFreshForChecksReader(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{Checks: true})
	fake.SetProbe(repoA, true)

	for range 3 {
		for range 5 {
			tick(c, clk, time.Minute)
		}
		mustRead(t, c, k, checksRead(time.Hour))
	}
	refs, opts := fake.GetManyRefs(), fake.GetManyOptions()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}}
	for i := 1; i < len(refs); i++ {
		if opts[i].Checks && slices.Equal(refs[i], want) {
			return
		}
	}
	t.Fatalf("GetMany calls = %v %v, want a scheduled checks fetch of #1", refs, opts)
}

func TestSchedWarmMaxAgeRefetchesChecksWhileProbeUnchanged(t *testing.T) {
	c, clk, fake := newTestCache(t, withLease(time.Hour))
	open := openChange(repoA, 1)
	fake.SetChanges(repoA, []forge.Change{open})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{Checks: true})
	n := fake.Calls("GetMany")
	fake.SetProbe(repoA, false)
	fake.SetChanges(repoA, []forge.Change{withRollup(open, forge.RollupFail)})

	for i := range 15 {
		if i%5 == 0 {
			mustRead(t, c, k, checksRead(time.Hour))
		}
		tick(c, clk, 2*time.Minute)
	}
	refs, opts := fake.GetManyRefs(), fake.GetManyOptions()
	want := []forge.ChangeRef{{Repo: repoA, Number: 1}}
	fetched := false
	for i := n; i < len(refs); i++ {
		fetched = fetched || opts[i].Checks && slices.Equal(refs[i], want)
	}
	if !fetched {
		t.Fatalf("GetMany calls after the read = %v %v, want a WarmMaxAge checks fetch of #1", refs[n:], opts[n:])
	}
	if got := mustRead(t, c, k, checksRead(time.Hour)).Changes[0].Checks.Rollup; got != forge.RollupFail {
		t.Fatalf("rollup = %s, want fail", got)
	}
}
