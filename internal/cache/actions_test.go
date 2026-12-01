package cache

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/forgetest"
)

func refChecks(sha string, rollup forge.Rollup) forge.RefChecks {
	return forge.RefChecks{Repo: repoA, SHA: sha, Checks: forge.Checks{Rollup: rollup}}
}

func mustReadRefChecks(t *testing.T, c *Cache, ref string, o ReadOpts) forge.RefChecks {
	t.Helper()
	rc, _, err := c.ReadRefChecks(context.Background(), repoA, ref, o)
	if err != nil {
		t.Fatalf("ReadRefChecks(%s): %v", ref, err)
	}
	return rc
}

func mustReadRuns(t *testing.T, c *Cache, branch string, o ReadOpts) forge.RunList {
	t.Helper()
	rl, _, err := c.ReadRuns(context.Background(), repoA, branch, o)
	if err != nil {
		t.Fatalf("ReadRuns(%q): %v", branch, err)
	}
	return rl
}

// loggedEvents returns every event emitted so far, oldest first.
func loggedEvents(c *Cache) []forge.ChangeEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	l := c.events
	evs := make([]forge.ChangeEvent, len(l.ring))
	for i := range l.ring {
		evs[i] = l.ring[(l.head+i)%len(l.ring)]
	}
	return evs
}

func TestReadRefChecksServesFreshWithinMaxAge(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))

	rc, fetchedAt, err := c.ReadRefChecks(context.Background(), repoA, "main", ReadOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if rc.SHA != "s1" || rc.Ref != "main" || rc.Checks.Rollup != forge.RollupPass {
		t.Fatalf("ref checks = %+v", rc)
	}
	if !fetchedAt.Equal(clk.Now()) {
		t.Fatalf("fetchedAt = %v, want %v", fetchedAt, clk.Now())
	}
	clk.Advance(29 * time.Second)
	mustReadRefChecks(t, c, "main", ReadOpts{})
	wantCalls(t, fake, "RefChecks", 1)

	clk.Advance(2 * time.Second)
	mustReadRefChecks(t, c, "main", ReadOpts{})
	wantCalls(t, fake, "RefChecks", 2)
}

func TestReadRefChecksMaxAgeZeroRefetches(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))

	mustReadRefChecks(t, c, "main", ReadOpts{})
	fake.SetRefChecks(repoA, "main", refChecks("s2", forge.RollupPass))
	if rc := mustReadRefChecks(t, c, "main", maxAge(0)); rc.SHA != "s2" {
		t.Fatalf("sha = %q, want s2", rc.SHA)
	}
	wantCalls(t, fake, "RefChecks", 2)
}

func TestReadRunAbsentIsCachedForNegativeTTL(t *testing.T) {
	c, clk, fake := newTestCache(t)

	for range 2 {
		if _, _, err := c.ReadRun(context.Background(), repoA, 7, maxAge(time.Hour)); !errors.Is(err, forge.ErrNotFound) {
			t.Fatalf("err = %v, want ErrNotFound", err)
		}
	}
	wantCalls(t, fake, "Run", 1)

	clk.Advance(c.o.NegativeTTL)
	if _, _, err := c.ReadRun(context.Background(), repoA, 7, maxAge(time.Hour)); !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	wantCalls(t, fake, "Run", 2)
}

func TestReadJobReturnsStoredJob(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetJob(repoA, forge.Job{ID: 3, RunID: 7, Name: "build", Status: "queued"})

	for range 2 {
		job, _, err := c.ReadJob(context.Background(), repoA, 3, ReadOpts{})
		if err != nil || job.Name != "build" {
			t.Fatalf("ReadJob = %+v, %v", job, err)
		}
	}
	wantCalls(t, fake, "Job", 1)
}

func TestActionsUnsupportedProvider(t *testing.T) {
	c, fake := newPlainCache(t)
	ctx := context.Background()

	_, _, err1 := c.ReadRefChecks(ctx, repoA, "main", ReadOpts{})
	_, _, err2 := c.ReadRuns(ctx, repoA, "", ReadOpts{})
	_, _, err3 := c.ReadRun(ctx, repoA, 1, ReadOpts{})
	_, _, err4 := c.ReadJob(ctx, repoA, 1, ReadOpts{})
	for i, err := range []error{err1, err2, err3, err4} {
		if !errors.Is(err, forge.ErrUnsupported) {
			t.Fatalf("read %d: err = %v, want ErrUnsupported", i, err)
		}
	}
	for _, m := range []string{"RefChecks", "Runs", "Run", "Job"} {
		wantCalls(t, fake, m, 0)
	}
	if len(c.actions) != 0 {
		t.Fatalf("actions entries = %d, want 0", len(c.actions))
	}
}

func TestActionsUnknownProvider(t *testing.T) {
	c, _, _ := newTestCache(t)

	other := forge.RepoRef{Forge: "gitlab", Host: "gitlab.com", Owner: "o", Name: "a"}
	if _, _, err := c.ReadRuns(context.Background(), other, "", ReadOpts{}); !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestActionsPausedProviderReturnsPauseWithoutCalling(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetError("Runs", &forge.RateLimitError{RetryAfter: clk.Now().Add(time.Minute)})
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))

	var rl *forge.RateLimitError
	if _, _, err := c.ReadRuns(context.Background(), repoA, "", ReadOpts{}); !errors.As(err, &rl) {
		t.Fatalf("ReadRuns err = %v, want RateLimitError", err)
	}
	if _, _, err := c.ReadRefChecks(context.Background(), repoA, "main", ReadOpts{}); !errors.As(err, &rl) {
		t.Fatalf("ReadRefChecks err = %v, want RateLimitError", err)
	}
	wantCalls(t, fake, "RefChecks", 0)

	clk.Advance(time.Minute)
	mustReadRefChecks(t, c, "main", ReadOpts{})
	wantCalls(t, fake, "RefChecks", 1)
}

func TestActionsRateLimitPausesAndKeepsValue(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))
	mustReadRefChecks(t, c, "main", ReadOpts{})

	until := clk.Now().Add(time.Hour)
	fake.SetError("RefChecks", &forge.RateLimitError{RetryAfter: until})
	var rl *forge.RateLimitError
	if _, _, err := c.ReadRefChecks(context.Background(), repoA, "main", maxAge(0)); !errors.As(err, &rl) {
		t.Fatalf("err = %v, want RateLimitError", err)
	}
	if got := c.Stats().PausedUntil[provKey]; !got.Equal(until) {
		t.Fatalf("PausedUntil = %v, want %v", got, until)
	}

	c.mu.Lock()
	e := c.actions[forge.RefChecksKey(repoA, "main")]
	ok, sha, lastErr := e.ok, e.refChecks.SHA, e.lastErr
	c.mu.Unlock()
	if !ok || sha != "s1" || !errors.As(lastErr, &rl) {
		t.Fatalf("entry ok=%v sha=%q lastErr=%v, want the stored value and the error", ok, sha, lastErr)
	}
}

func TestActionsFetchErrorIsReturnedAndNotCached(t *testing.T) {
	c, _, fake := newTestCache(t)
	boom := errors.New("boom")
	fake.SetError("Job", boom)

	if _, _, err := c.ReadJob(context.Background(), repoA, 3, ReadOpts{}); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	fake.SetError("Job", nil)
	fake.SetJob(repoA, forge.Job{ID: 3})
	if _, _, err := c.ReadJob(context.Background(), repoA, 3, ReadOpts{}); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, fake, "Job", 2)
}

func TestActionsConcurrentReadsShareOneCall(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRuns(repoA, []forge.Run{testRun(1, "queued", "", 1, runsT0)})
	fake.Gate()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if rl, _, err := c.ReadRuns(context.Background(), repoA, "main", ReadOpts{}); err != nil || len(rl.Runs) != 1 {
				t.Errorf("ReadRuns = %+v, %v", rl, err)
			}
		})
	}
	waitEntered(t, fake, "Runs")
	// Let the other readers reach the in-flight fetch before releasing it.
	time.Sleep(50 * time.Millisecond)
	fake.Release()
	wg.Wait()
	wantCalls(t, fake, "Runs", 1)
}

func TestReadRunsBranchesAreSeparateEntries(t *testing.T) {
	c, _, fake := newTestCache(t)
	other := testRun(2, "queued", "", 1, runsT0)
	other.Branch = "dev"
	fake.SetRuns(repoA, []forge.Run{other, testRun(1, "queued", "", 1, runsT0)})

	if all := mustReadRuns(t, c, "", ReadOpts{}); len(all.Runs) != 2 {
		t.Fatalf("all runs = %d, want 2", len(all.Runs))
	}
	if main := mustReadRuns(t, c, "main", ReadOpts{}); len(main.Runs) != 1 || main.Runs[0].ID != 1 {
		t.Fatalf("main runs = %+v, want run 1", main.Runs)
	}
	wantCalls(t, fake, "Runs", 2)
	if len(c.actions) != 2 {
		t.Fatalf("actions entries = %d, want 2", len(c.actions))
	}
}

func TestActionsReadsCreateNoPREntries(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))

	mustReadRefChecks(t, c, "main", ReadOpts{})
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.changes) != 0 || len(c.lists) != 0 || len(c.actions) != 1 {
		t.Fatalf("changes=%d lists=%d actions=%d, want 0 0 1", len(c.changes), len(c.lists), len(c.actions))
	}
}

func TestActionsKeyRejectedByRead(t *testing.T) {
	c, _, fake := newTestCache(t)

	for _, k := range []forge.Key{
		forge.RefChecksKey(repoA, "main"), forge.RunsKey(repoA, ""),
		forge.RunKey(repoA, 1), forge.JobKey(repoA, 1),
	} {
		if _, err := c.Read(context.Background(), k, ReadOpts{}); !errors.Is(err, forge.ErrUnsupported) {
			t.Fatalf("Read(%s) err = %v, want ErrUnsupported", k, err)
		}
	}
	if len(c.changes) != 0 || len(c.lists) != 0 || len(c.actions) != 0 {
		t.Fatalf("changes=%d lists=%d actions=%d, want none", len(c.changes), len(c.lists), len(c.actions))
	}
	wantCalls(t, fake, "ListOpen", 0)
}

func TestActionsRefChecksStoreDiffsAgainstLastValue(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))
	mustReadRefChecks(t, c, "main", ReadOpts{})
	if evs := loggedEvents(c); len(evs) != 0 {
		t.Fatalf("first store emitted %v", eventTypes(evs))
	}

	fake.SetRefChecks(repoA, "main", refChecks("s2", forge.RollupPending))
	mustReadRefChecks(t, c, "main", maxAge(0))
	evs := loggedEvents(c)
	wantTypes(t, evs, forge.EventRefChecksStarted)
	if evs[0].Ref != "main" || evs[0].SHA != "s2" || evs[0].Repo != repoA {
		t.Fatalf("event = %+v", evs[0])
	}
}

func TestActionsRunsStoreEmitsThroughSharedBase(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRuns(repoA, nil)
	mustReadRuns(t, c, "main", ReadOpts{})

	fake.SetRuns(repoA, []forge.Run{testRun(1, "in_progress", "", 1, runsT0)})
	mustReadRuns(t, c, "main", maxAge(0))
	wantTypes(t, loggedEvents(c), forge.EventRunCreated)

	fake.SetRun(repoA, testRun(1, "completed", "success", 1, runsT0))
	if _, _, err := c.ReadRun(context.Background(), repoA, 1, ReadOpts{}); err != nil {
		t.Fatal(err)
	}
	wantTypes(t, loggedEvents(c), forge.EventRunCreated, forge.EventRunCompleted)

	fake.SetRuns(repoA, []forge.Run{testRun(1, "completed", "success", 1, runsT0)})
	mustReadRuns(t, c, "main", maxAge(0))
	wantTypes(t, loggedEvents(c), forge.EventRunCreated, forge.EventRunCompleted)
}

func refWatchTypes() []forge.EventType {
	return []forge.EventType{forge.EventRefChecksStarted, forge.EventRefChecksCompleted}
}

func TestTickRefWatcherGetsRefChecksStarted(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupNone))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()})

	c.Tick(ctx)
	wantNoEvent(t, ch)

	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	ev := recvEvent(t, ch)
	if ev.Type != forge.EventRefChecksStarted || ev.Ref != "main" || ev.SHA != "s1" {
		t.Fatalf("event = %+v, want ref_checks.started for main@s1", ev)
	}
	wantNoEvent(t, ch)
}

func TestTickRefWatcherGetsRefChecksCompleted(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()})

	c.Tick(ctx)
	wantNoEvent(t, ch)

	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPass))
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	ev := recvEvent(t, ch)
	if ev.Type != forge.EventRefChecksCompleted || ev.Old != string(forge.RollupPending) || ev.New != string(forge.RollupPass) {
		t.Fatalf("event = %+v, want ref_checks.completed pending→pass", ev)
	}
	wantNoEvent(t, ch)
}

func TestTickNeverPollsUnwatchedActions(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	fake.SetJob(repoA, forge.Job{ID: 3, Status: "in_progress"})
	mustReadRefChecks(t, c, "main", ReadOpts{})
	if _, _, err := c.ReadJob(context.Background(), repoA, 3, ReadOpts{}); err != nil {
		t.Fatal(err)
	}

	for range 4 {
		clk.Advance(c.o.HotInterval)
		c.Tick(context.Background())
	}
	wantCalls(t, fake, "RefChecks", 1)
	wantCalls(t, fake, "Job", 1)
}

func TestTickPollsCompletedRunAtWarmInterval(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRun(repoA, testRun(5, "completed", "success", 1, runsT0))
	mustSubscribe(t, c, Filter{Repo: repoA, RunID: 5})

	c.Tick(ctx)
	wantCalls(t, fake, "Run", 1)
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	wantCalls(t, fake, "Run", 1)
	clk.Advance(c.o.WarmInterval - c.o.HotInterval)
	c.Tick(ctx)
	wantCalls(t, fake, "Run", 2)
}

func TestTickPollsInProgressRunAtHotInterval(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRun(repoA, testRun(5, "in_progress", "", 1, runsT0))
	mustSubscribe(t, c, Filter{Repo: repoA, RunID: 5})

	c.Tick(ctx)
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	wantCalls(t, fake, "Run", 2)
}

func TestTickSkipsPausedProviderActions(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetError("Runs", &forge.RateLimitError{RetryAfter: clk.Now().Add(time.Minute)})
	if _, _, err := c.ReadRuns(ctx, repoA, "", ReadOpts{}); err == nil {
		t.Fatal("ReadRuns: want rate limit error")
	}
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()})

	c.Tick(ctx)
	wantCalls(t, fake, "RefChecks", 0)
	clk.Advance(time.Minute)
	c.Tick(ctx)
	wantCalls(t, fake, "RefChecks", 1)
}

func TestTickFailedActionPollBacksOff(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	fake.SetError("RefChecks", errors.New("boom"))
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()})

	c.Tick(ctx)
	wantCalls(t, fake, "RefChecks", 1)
	fake.SetError("RefChecks", nil)
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	wantCalls(t, fake, "RefChecks", 1)
	clk.Advance(c.o.HotInterval)
	c.Tick(ctx)
	wantCalls(t, fake, "RefChecks", 2)
}

func TestTickEvictsUnreadActionsAndPrunesRunBase(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRuns(repoA, []forge.Run{testRun(5, "in_progress", "", 1, runsT0)})
	mustReadRuns(t, c, "main", ReadOpts{})
	if _, _, err := c.ReadRun(ctx, repoA, 5, ReadOpts{}); err != nil {
		t.Fatal(err)
	}

	clk.Advance(c.o.EvictAfter)
	c.Tick(ctx)
	c.mu.Lock()
	entries, bases := len(c.actions), len(c.runBase)
	c.mu.Unlock()
	if entries != 0 || bases != 0 {
		t.Fatalf("actions=%d runBase repos=%d, want 0 0", entries, bases)
	}

	fake.SetRun(repoA, testRun(5, "completed", "success", 1, runsT0))
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, RunID: 5})
	c.Tick(ctx)
	wantCalls(t, fake, "Run", 2)
	wantNoEvent(t, ch)
}

func TestTickEvictionKeepsRunBaseOfSurvivingEntries(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRuns(repoA, []forge.Run{testRun(5, "in_progress", "", 1, runsT0), testRun(6, "in_progress", "", 1, runsT0)})
	mustReadRuns(t, c, "", ReadOpts{})
	clk.Advance(c.o.EvictAfter / 2)
	if _, _, err := c.ReadRun(ctx, repoA, 6, ReadOpts{}); err != nil {
		t.Fatal(err)
	}

	clk.Advance(c.o.EvictAfter / 2)
	c.Tick(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	base := c.runBase[repoA]
	if len(c.actions) != 1 || len(base) != 1 || base[6].status != "in_progress" {
		t.Fatalf("actions=%d runBase=%+v, want only run 6", len(c.actions), base)
	}
}

func TestResubscribeWithinEvictAfterKeepsRefChecksBaseline(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	f := Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()}
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupNone))
	_, cancel := mustSubscribe(t, c, f)
	c.Tick(ctx)
	cancel()

	clk.Advance(c.o.EvictAfter / 2)
	c.Tick(ctx)
	ch, _ := mustSubscribe(t, c, f)
	fake.SetRefChecks(repoA, "main", refChecks("s1", forge.RollupPending))
	c.Tick(ctx)
	if ev := recvEvent(t, ch); ev.Type != forge.EventRefChecksStarted {
		t.Fatalf("event = %+v, want ref_checks.started", ev)
	}
	wantCalls(t, fake, "RefChecks", 2)
}

func TestInvalidateRunRefetchesFreshEntry(t *testing.T) {
	c, _, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetRun(repoA, testRun(5, "in_progress", "", 1, runsT0))
	if _, _, err := c.ReadRun(ctx, repoA, 5, ReadOpts{}); err != nil {
		t.Fatal(err)
	}

	fake.SetRun(repoA, testRun(5, "completed", "success", 1, runsT0))
	if err := c.Invalidate(ctx, forge.RunKey(repoA, 5)); err != nil {
		t.Fatal(err)
	}
	wantCalls(t, fake, "Run", 2)
	if run, _, err := c.ReadRun(ctx, repoA, 5, ReadOpts{}); err != nil || run.Status != "completed" {
		t.Fatalf("ReadRun = %+v, %v, want completed", run, err)
	}
	wantCalls(t, fake, "Run", 2)
}

func TestInvalidateActionWhilePausedReturnsPause(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ctx := context.Background()
	fake.SetError("Runs", &forge.RateLimitError{RetryAfter: clk.Now().Add(time.Minute)})
	if _, _, err := c.ReadRuns(ctx, repoA, "", ReadOpts{}); err == nil {
		t.Fatal("ReadRuns: want rate limit error")
	}

	var rl *forge.RateLimitError
	if err := c.Invalidate(ctx, forge.RunKey(repoA, 5)); !errors.As(err, &rl) {
		t.Fatalf("err = %v, want RateLimitError", err)
	}
	wantCalls(t, fake, "Run", 0)
}

type restBudgetFake struct {
	*forgetest.Fake
	b forge.Budget
}

func (f restBudgetFake) RESTBudget() (forge.Budget, bool) { return f.b, true }

func TestStatsCountsActionsEntries(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetRefChecks(repoA, "dev", refChecks("s1", forge.RollupPass))
	mustReadRefChecks(t, c, "dev", ReadOpts{})
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: refWatchTypes()})

	s := c.Stats()
	if s.Keys != 2 || s.Hot != 1 || s.Cold != 1 {
		t.Fatalf("keys=%d hot=%d cold=%d, want 2 1 1", s.Keys, s.Hot, s.Cold)
	}
}

func TestStatsRESTBudget(t *testing.T) {
	b := forge.Budget{Resource: "core", Limit: 5000, Remaining: 4900}
	c := New(map[string]forge.Provider{provKey: restBudgetFake{Fake: forgetest.New(), b: b}}, DefaultOptions())

	if got := c.Stats().RESTBudget[provKey]; got != b {
		t.Fatalf("RESTBudget = %+v, want %+v", got, b)
	}
}
