package cache

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

func recvEvent(t *testing.T, ch <-chan forge.ChangeEvent) forge.ChangeEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event within 5s")
		return forge.ChangeEvent{}
	}
}

// wantNoEvent is only called after the synchronous call that would publish
// has returned, so an immediate poll is enough.
func wantNoEvent(t *testing.T, ch <-chan forge.ChangeEvent) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if ok {
			t.Fatalf("unexpected event %+v", ev)
		}
	default:
	}
}

func mustSubscribe(t *testing.T, c *Cache, f Filter) (<-chan forge.ChangeEvent, func()) {
	t.Helper()
	ch, cancel, err := c.Subscribe(f)
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	t.Cleanup(cancel)
	return ch, cancel
}

func withMergeable(c forge.Change, m forge.Mergeable) forge.Change {
	c.Mergeable = m
	return c
}

func TestWatchReceivesTypedEvent(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})

	fake.SetChanges(repoA, []forge.Change{withMergeable(openChange(repoA, 1), forge.MergeableConflict)})
	mustInvalidate(t, c, k)

	ev := recvEvent(t, ch)
	if ev.Type != forge.EventMergeableChanged || ev.Repo != repoA || ev.Number != 1 ||
		ev.New != string(forge.MergeableConflict) || !ev.At.Equal(clk.Now()) {
		t.Fatalf("event = %+v", ev)
	}
	wantNoEvent(t, ch)
}

func TestWatchIdenticalRefetchEmitsNothing(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})

	mustInvalidate(t, c, k)
	wantCalls(t, fake, "GetMany", 2)
	wantNoEvent(t, ch)
}

func TestWatchNumberFilter(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1), openChange(repoA, 2)})
	k1, k2 := forge.ChangeKey(repoA, 1), forge.ChangeKey(repoA, 2)
	mustRead(t, c, k1, ReadOpts{})
	mustRead(t, c, k2, ReadOpts{})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Number: 2})

	fake.SetChanges(repoA, []forge.Change{
		withMergeable(openChange(repoA, 1), forge.MergeableConflict),
		withMergeable(openChange(repoA, 2), forge.MergeableConflict),
	})
	mustInvalidate(t, c, k1)
	wantNoEvent(t, ch)

	mustInvalidate(t, c, k2)
	if ev := recvEvent(t, ch); ev.Number != 2 || ev.Type != forge.EventMergeableChanged {
		t.Fatalf("event = %+v", ev)
	}
}

func TestWatchRepoFilterExcludesOtherRepos(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoB, []forge.Change{openChange(repoB, 1)})
	k := forge.ChangeKey(repoB, 1)
	mustRead(t, c, k, ReadOpts{})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})

	fake.SetChanges(repoB, []forge.Change{withMergeable(openChange(repoB, 1), forge.MergeableConflict)})
	mustInvalidate(t, c, k)
	wantNoEvent(t, ch)
}

func TestWatchTypesFilter(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Types: []forge.EventType{forge.EventDraftChanged}})

	fake.SetChanges(repoA, []forge.Change{withMergeable(openChange(repoA, 1), forge.MergeableConflict)})
	mustInvalidate(t, c, k)
	wantNoEvent(t, ch)

	drafted := withMergeable(openChange(repoA, 1), forge.MergeableConflict)
	drafted.Draft = true
	fake.SetChanges(repoA, []forge.Change{drafted})
	mustInvalidate(t, c, k)
	if ev := recvEvent(t, ch); ev.Type != forge.EventDraftChanged || ev.Old != "ready" || ev.New != "draft" {
		t.Fatalf("event = %+v", ev)
	}
	wantNoEvent(t, ch)
}

func TestWatchKeepsKeyLeasedPastLeaseTTL(t *testing.T) {
	c, clk, fake := newTestCache(t)
	pending := withRollup(openChange(repoA, 1), forge.RollupPending)
	fake.SetChanges(repoA, []forge.Change{pending})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})

	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Number: 1})

	fake.SetChanges(repoA, []forge.Change{withRollup(pending, forge.RollupPass)})
	clk.Advance(DefaultOptions().LeaseTTL + time.Second)
	c.Tick(context.Background())

	wantCalls(t, fake, "GetMany", 2)
	if ev := recvEvent(t, ch); ev.Type != forge.EventChecksCompleted || ev.New != string(forge.RollupPass) {
		t.Fatalf("event = %+v", ev)
	}
}

func TestWatchCancelStopsDelivery(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{})

	ch, cancel := mustSubscribe(t, c, Filter{Repo: repoA})
	cancel()

	if _, ok := <-ch; ok {
		t.Fatal("channel delivered after cancel, want closed")
	}
	fake.SetChanges(repoA, []forge.Change{withMergeable(openChange(repoA, 1), forge.MergeableConflict)})
	mustInvalidate(t, c, k)
	wantNoEvent(t, ch)
	cancel()
}

func TestWatchSubscribeUnsupportedHost(t *testing.T) {
	c, _, fake := newTestCache(t)
	gitlab := forge.RepoRef{Forge: "gitlab", Host: "gitlab.com", Owner: "o", Name: "r"}

	ch, cancel, err := c.Subscribe(Filter{Repo: gitlab})
	if !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("Subscribe err = %v, want ErrUnsupported", err)
	}
	if ch != nil || cancel != nil {
		t.Fatalf("Subscribe returned ch=%v cancel=%v with an error", ch, cancel != nil)
	}

	c.Tick(context.Background())
	if got := totalCalls(fake); got != 0 {
		t.Fatalf("upstream calls = %d, want 0", got)
	}
}

func wantEventTypes(t *testing.T, ch <-chan forge.ChangeEvent, want ...forge.EventType) {
	t.Helper()
	for _, w := range want {
		if ev := recvEvent(t, ch); ev.Type != w {
			t.Fatalf("event = %+v, want type %s", ev, w)
		}
	}
	wantNoEvent(t, ch)
}

func TestWatchCheckEventsSurviveLightRefetch(t *testing.T) {
	c, _, fake := newTestCache(t)
	k := forge.ChangeKey(repoA, 1)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})
	fake.SetChanges(repoA, []forge.Change{withSHA(openChange(repoA, 1), "a")})
	mustRead(t, c, k, ReadOpts{Checks: true})

	pending := withRollup(withSHA(openChange(repoA, 1), "b"), forge.RollupPending)
	fake.SetChanges(repoA, []forge.Change{pending})
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))
	mustRead(t, c, k, checksRead(0))
	fake.SetChanges(repoA, []forge.Change{withRollup(pending, forge.RollupPass)})
	mustRead(t, c, k, checksRead(0))

	wantEventTypes(t, ch, forge.EventHeadChanged, forge.EventChecksStarted, forge.EventChecksCompleted)
}

func TestWatchLightRefetchAloneEmitsNoCheckEvent(t *testing.T) {
	c, _, fake := newTestCache(t)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})
	fake.SetChanges(repoA, []forge.Change{withSHA(openChange(repoA, 1), "a")})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})

	failed := withRollup(withSHA(openChange(repoA, 1), "b"), forge.RollupFail)
	fake.SetChanges(repoA, []forge.Change{failed})
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))

	wantEventTypes(t, ch, forge.EventHeadChanged)
}

func TestWatchChecksRewantedEmitsNoStaleEvent(t *testing.T) {
	c, clk, fake := newTestCache(t)
	k := forge.ChangeKey(repoA, 1)
	fake.SetChanges(repoA, []forge.Change{withSHA(openChange(repoA, 1), "a")})
	mustRead(t, c, k, ReadOpts{Checks: true})

	lease := DefaultOptions().LeaseTTL
	clk.Advance(lease / 2)
	mustRead(t, c, k, maxAge(time.Hour))
	clk.Advance(lease/2 + time.Second)
	fake.SetChanges(repoA, []forge.Change{withSHA(openChange(repoA, 1), "b")})
	mustRead(t, c, k, maxAge(0))

	fake.SetChanges(repoA, []forge.Change{withRollup(withSHA(openChange(repoA, 1), "b"), forge.RollupFail)})
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})
	mustRead(t, c, k, checksRead(0))
	wantNoEvent(t, ch)
}

func leasedActionKeys(c *Cache) []forge.Key {
	c.mu.Lock()
	defer c.mu.Unlock()
	var keys []forge.Key
	for k := range c.actions {
		keys = append(keys, k)
	}
	return keys
}

func TestFilterRepoWideIgnoresNonPREvent(t *testing.T) {
	c, clk, _ := newTestCache(t)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA})

	c.mu.Lock()
	c.emit(clk.Now(), []forge.ChangeEvent{
		{Type: forge.EventRefChecksStarted, Repo: repoA, Ref: "main"},
		{Type: forge.EventRunCreated, Repo: repoA, Ref: "main", RunID: 7},
	})
	c.mu.Unlock()

	wantNoEvent(t, ch)
}

func TestSubscribeRefWithRunTypesLeasesOnlyRuns(t *testing.T) {
	c, _, _ := newTestCache(t)
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main", Types: []forge.EventType{forge.EventRunCompleted}})

	got := leasedActionKeys(c)
	if len(got) != 1 || got[0] != forge.RunsKey(repoA, "main") {
		t.Fatalf("leased = %v, want only RunsKey(main)", got)
	}
}

func TestSubscribeHeadRefLeasesOnlyRefChecks(t *testing.T) {
	c, _, _ := newTestCache(t)
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "HEAD"})

	got := leasedActionKeys(c)
	if len(got) != 1 || got[0] != forge.RefChecksKey(repoA, "HEAD") {
		t.Fatalf("leased = %v, want only RefChecksKey(HEAD)", got)
	}
}

func TestSubscribeHeadRefWithOnlyRunTypesIsNoTarget(t *testing.T) {
	c, _, _ := newTestCache(t)
	_, cancel, err := c.Subscribe(Filter{Repo: repoA, Ref: "HEAD", Types: []forge.EventType{forge.EventRunCreated}})
	if !errors.Is(err, ErrNoTarget) {
		t.Fatalf("err = %v, want ErrNoTarget", err)
	}
	if cancel != nil {
		t.Fatal("cancel returned with an error")
	}
}

func TestSubscribeRefDoesNotLeaseRepoOpen(t *testing.T) {
	c, _, _ := newTestCache(t)
	mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main"})

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.watched(forge.RepoOpen(repoA)) {
		t.Fatal("ref subscriber watches RepoOpen")
	}
}

func TestSubscribeRunFilterReceivesOnlyItsCompleted(t *testing.T) {
	c, clk, _ := newTestCache(t)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, RunID: 7})

	c.mu.Lock()
	c.emit(clk.Now(), []forge.ChangeEvent{
		{Type: forge.EventRunCreated, Repo: repoA, Ref: "main", RunID: 7},
		{Type: forge.EventRunCompleted, Repo: repoA, Ref: "main", RunID: 8},
		{Type: forge.EventRunCompleted, Repo: repoA, Ref: "main", RunID: 7},
	})
	c.mu.Unlock()

	if ev := recvEvent(t, ch); ev.Type != forge.EventRunCompleted || ev.RunID != 7 {
		t.Fatalf("event = %+v", ev)
	}
	wantNoEvent(t, ch)
}

func TestSubscribeRefFilterReceivesRefEventsOnly(t *testing.T) {
	c, clk, _ := newTestCache(t)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Ref: "main"})

	c.mu.Lock()
	c.emit(clk.Now(), []forge.ChangeEvent{
		{Type: forge.EventRefChecksStarted, Repo: repoA, Ref: "dev"},
		{Type: forge.EventMergeableChanged, Repo: repoA, Number: 1},
		{Type: forge.EventRunCreated, Repo: repoA, Ref: "main", RunID: 7},
	})
	c.mu.Unlock()

	if ev := recvEvent(t, ch); ev.Type != forge.EventRunCreated {
		t.Fatalf("event = %+v", ev)
	}
	wantNoEvent(t, ch)
}

func TestSubscribeQualifiedRefKeepsRefChecksRawAndRunsNormalised(t *testing.T) {
	c, clk, _ := newTestCache(t)
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Ref: "refs/heads/main"})

	got := leasedActionKeys(c)
	want := []forge.Key{forge.RefChecksKey(repoA, "refs/heads/main"), forge.RunsKey(repoA, "main")}
	if len(got) != 2 || !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("leased = %v, want %v", got, want)
	}

	c.mu.Lock()
	c.emit(clk.Now(), []forge.ChangeEvent{
		{Type: forge.EventRefChecksStarted, Repo: repoA, Ref: "main"},
		{Type: forge.EventRefChecksStarted, Repo: repoA, Ref: "refs/heads/main"},
		{Type: forge.EventRunCreated, Repo: repoA, Ref: "main", RunID: 7},
		{Type: forge.EventRunCreated, Repo: repoA, Ref: "refs/heads/main", RunID: 8},
	})
	c.mu.Unlock()

	if ev := recvEvent(t, ch); ev.Type != forge.EventRefChecksStarted || ev.Ref != "refs/heads/main" {
		t.Fatalf("first event = %+v", ev)
	}
	if ev := recvEvent(t, ch); ev.Type != forge.EventRunCreated || ev.RunID != 7 {
		t.Fatalf("second event = %+v", ev)
	}
	wantNoEvent(t, ch)
}

func TestSubscribeActionsUnsupportedHost(t *testing.T) {
	c, _, _ := newTestCache(t)
	gitlab := forge.RepoRef{Forge: "gitlab", Host: "gitlab.com", Owner: "o", Name: "r"}

	_, _, err := c.Subscribe(Filter{Repo: gitlab, Ref: "main"})
	if !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
