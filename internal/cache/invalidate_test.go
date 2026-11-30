package cache

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
)

func mustInvalidate(t *testing.T, c *Cache, k forge.Key) {
	t.Helper()
	if err := c.Invalidate(context.Background(), k); err != nil {
		t.Fatalf("Invalidate(%s): %v", k, err)
	}
}

func TestInvalidateChangeFetchesWhenFresh(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	k := forge.ChangeKey(repoA, 1)

	mustRead(t, c, k, ReadOpts{})
	wantCalls(t, fake, "GetMany", 1)

	mustInvalidate(t, c, k)
	wantCalls(t, fake, "GetMany", 2)
}

func TestInvalidateChangeMarksHot(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{openChange(repoA, 1)})
	fake.SetProbe(repoA, false)
	k := forge.ChangeKey(repoA, 1)

	mustRead(t, c, k, ReadOpts{})
	mustInvalidate(t, c, k)
	wantCalls(t, fake, "GetMany", 2)

	clk.Advance(25 * time.Second)
	c.Tick(context.Background())
	wantCalls(t, fake, "GetMany", 3)

	clk.Advance(4*time.Minute + 36*time.Second) // 5m1s after the invalidate
	c.Tick(context.Background())
	wantCalls(t, fake, "GetMany", 3)
}

func TestInvalidateRepoOpenRefetchesListAndStalesEntries(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{
		openChange(repoA, 1),
		withState(openChange(repoA, 3), forge.StateMerged),
	})
	list := forge.RepoOpen(repoA)
	nonMember := forge.ChangeKey(repoA, 3)

	mustRead(t, c, list, ReadOpts{})
	mustRead(t, c, nonMember, ReadOpts{})
	wantCalls(t, fake, "ListOpen", 1)
	wantCalls(t, fake, "GetMany", 1)

	mustRead(t, c, nonMember, maxAge(time.Hour))
	wantCalls(t, fake, "GetMany", 1)

	mustInvalidate(t, c, list)
	wantCalls(t, fake, "ListOpen", 2)

	mustRead(t, c, nonMember, maxAge(time.Hour))
	wantCalls(t, fake, "GetMany", 2)
}

// heldListOpen answers ListOpen from the snapshot taken at call entry, then
// holds the answer until release closes.
type heldListOpen struct {
	*forgetest.Fake
	entered chan struct{}
	release chan struct{}
}

func (h heldListOpen) ListOpen(ctx context.Context, r forge.RepoRef) ([]forge.Change, error) {
	cs, err := h.Fake.ListOpen(ctx, r)
	close(h.entered)
	<-h.release
	return cs, err
}

func TestInvalidateNotOverwrittenByEarlierStartedListFetch(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	fake := forgetest.New()
	held := heldListOpen{Fake: fake, entered: make(chan struct{}), release: make(chan struct{})}
	o := DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	c := New(map[string]forge.Provider{provKey: held}, o)
	open := openChange(repoA, 1)
	fake.SetChanges(repoA, []forge.Change{open})
	k := forge.ChangeKey(repoA, 1)
	mustRead(t, c, k, ReadOpts{})
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Number: 1})

	listDone := make(chan error, 1)
	go func() {
		_, err := c.Read(context.Background(), forge.RepoOpen(repoA), ReadOpts{})
		listDone <- err
	}()
	<-held.entered // the list holds #1 open

	clk.Advance(time.Second)
	fake.SetChanges(repoA, []forge.Change{withState(open, forge.StateMerged)})
	mustInvalidate(t, c, k)
	close(held.release)
	if err := <-listDone; err != nil {
		t.Fatalf("list Read: %v", err)
	}

	if got := mustRead(t, c, k, ReadOpts{}).Changes[0].State; got != forge.StateMerged {
		t.Fatalf("state after the earlier-started list stored = %s, want merged", got)
	}
	ev := recvEvent(t, ch)
	if ev.Type != forge.EventStateChanged || ev.Old != "open" || ev.New != "merged" {
		t.Fatalf("event = %+v, want state open→merged", ev)
	}
	wantNoEvent(t, ch)
}

// heldGetMany is heldListOpen whose GetMany likewise answers from its entry
// snapshot and holds until gmRelease closes.
type heldGetMany struct {
	heldListOpen
	gmEntered chan struct{}
	gmRelease chan struct{}
}

func (h heldGetMany) GetMany(ctx context.Context, refs []forge.ChangeRef, o forge.FetchOptions) (map[forge.ChangeRef]forge.Fetched, error) {
	got, err := h.Fake.GetMany(ctx, refs, o)
	close(h.gmEntered)
	<-h.gmRelease
	return got, err
}

func TestInvalidateNotDroppedByEarlierStartedListFinishingFirst(t *testing.T) {
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	fake := forgetest.New()
	held := heldGetMany{
		heldListOpen: heldListOpen{Fake: fake, entered: make(chan struct{}), release: make(chan struct{})},
		gmEntered:    make(chan struct{}),
		gmRelease:    make(chan struct{}),
	}
	o := DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	c := New(map[string]forge.Provider{provKey: held}, o)
	open := openChange(repoA, 1)
	fake.SetChanges(repoA, []forge.Change{open})
	k := forge.ChangeKey(repoA, 1)
	c.mu.Lock()
	c.store(clk.Now(), clk.Now(), []forge.Change{open})
	c.mu.Unlock()
	ch, _ := mustSubscribe(t, c, Filter{Repo: repoA, Number: 1})

	listDone := make(chan error, 1)
	go func() {
		_, err := c.Read(context.Background(), forge.RepoOpen(repoA), ReadOpts{})
		listDone <- err
	}()
	<-held.entered // t0: the list holds #1 open

	clk.Advance(time.Second)
	fake.SetChanges(repoA, []forge.Change{withState(open, forge.StateMerged)})
	invDone := make(chan error, 1)
	go func() { invDone <- c.Invalidate(context.Background(), k) }()
	<-held.gmEntered // t1: GetMany holds #1 merged

	clk.Advance(time.Second) // t2
	close(held.release)
	if err := <-listDone; err != nil {
		t.Fatalf("list Read: %v", err)
	}
	close(held.gmRelease)
	if err := <-invDone; err != nil {
		t.Fatalf("Invalidate: %v", err)
	}

	if got := mustRead(t, c, k, ReadOpts{}).Changes[0].State; got != forge.StateMerged {
		t.Fatalf("state after the later-started invalidate stored = %s, want merged", got)
	}
	ev := recvEvent(t, ch)
	if ev.Type != forge.EventStateChanged || ev.Old != "open" || ev.New != "merged" {
		t.Fatalf("event = %+v, want state open→merged", ev)
	}
	wantNoEvent(t, ch)
}

func TestInvalidateReheatsDormantByBranch(t *testing.T) {
	c, clk, fake, k := dormantBranch(t)
	mustInvalidate(t, c, k)
	n := fake.Calls("ByBranch")
	ticksFor(c, clk, time.Minute, 10*time.Minute)
	if got := fake.Calls("ByBranch"); got <= n {
		t.Fatalf("ByBranch calls = %d, want more than %d after Invalidate", got, n)
	}
}

func TestChecksFetchAdoptedPastLaterStartedLightList(t *testing.T) {
	c, clk, fake, g := newGatedCache()
	fake.SetChanges(repoA, []forge.Change{withRollup(openChange(repoA, 1), forge.RollupFail)})
	k := forge.ChangeKey(repoA, 1)

	type readResult struct {
		res Result
		err error
	}
	checksDone := make(chan readResult, 1)
	held := g.hold(callChecks)
	go func() {
		res, err := c.Read(context.Background(), k, checksRead(0))
		checksDone <- readResult{res, err}
	}()
	<-held.entered

	clk.Advance(time.Second)
	mustRead(t, c, forge.RepoOpen(repoA), maxAge(0))
	close(held.release)
	got := <-checksDone
	if got.err != nil {
		t.Fatalf("checks Read: %v", got.err)
	}
	if ch := got.res.Changes[0].Checks; ch.Omitted || ch.Rollup != forge.RollupFail {
		t.Fatalf("checks = %+v, want the fetched fail rollup", ch)
	}
}

// wantChecksFetch fails unless exactly one GetMany, with checks, ran since
// the before-th call.
func wantChecksFetch(t *testing.T, fake *forgetest.Fake, before int) {
	t.Helper()
	opts := fake.GetManyOptions()
	if len(opts) != before+1 || !opts[before].Checks {
		t.Fatalf("GetMany options since call %d = %v, want one checks fetch", before, opts[before:])
	}
}

func TestInvalidateListRefetchesCarriedChecks(t *testing.T) {
	k := forge.ChangeKey(repoA, 1)
	branch := forge.ByBranch(repoA, "feat")
	query := forge.Query("github", "q", 10)
	for _, tc := range []struct {
		name       string
		invalidate forge.Key
		read       forge.Key
	}{
		{"repo-open then change", forge.RepoOpen(repoA), k},
		{"repo-open then list", forge.RepoOpen(repoA), forge.RepoOpen(repoA)},
		{"by-branch then change", branch, k},
		{"by-branch then list", branch, branch},
		{"query then change", query, k},
		{"query then list", query, query},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, clk, fake := newTestCache(t)
			pending := withRollup(withBranch(withSHA(openChange(repoA, 1), "a"), "feat"), forge.RollupPending)
			fake.SetChanges(repoA, []forge.Change{pending})
			fake.SetSearch("q", []forge.Change{pending})
			mustRead(t, c, k, ReadOpts{Checks: true})
			if tc.invalidate.Kind != forge.KindRepoOpen {
				mustRead(t, c, tc.invalidate, ReadOpts{}) // Invalidate touches only the members a list holds
			}

			clk.Advance(time.Second)
			fake.SetChanges(repoA, []forge.Change{withRollup(pending, forge.RollupFail)})
			fake.SetSearch("q", []forge.Change{withRollup(pending, forge.RollupFail)})
			mustInvalidate(t, c, tc.invalidate)
			before := fake.Calls("GetMany")

			res := mustRead(t, c, tc.read, ReadOpts{Checks: true})
			if ch := res.Changes[0].Checks; ch.Omitted || ch.Rollup != forge.RollupFail {
				t.Fatalf("checks = %+v, want the refetched fail rollup", ch)
			}
			wantChecksFetch(t, fake, before)
		})
	}
}

func TestProbeUnchangedKeepsInvalidatedChecksStale(t *testing.T) {
	c, clk, fake := newTestCache(t)
	ch := withSHA(openChange(repoA, 1), "a")
	fake.SetChanges(repoA, []forge.Change{ch})
	fake.SetProbe(repoA, false)
	k := forge.ChangeKey(repoA, 1)
	list := forge.RepoOpen(repoA)
	mustRead(t, c, k, ReadOpts{Checks: true})
	mustRead(t, c, list, ReadOpts{})

	fake.SetChanges(repoA, []forge.Change{withRollup(ch, forge.RollupFail)})
	mustInvalidate(t, c, list)
	clk.Advance(4 * time.Minute)                 // the list is quiet once
	fake.SetError("GetMany", errors.New("boom")) // the tick's checks poll fails, the probe then revalidates
	c.Tick(context.Background())
	wantCalls(t, fake, "Probe", 1)
	wantCalls(t, fake, "GetMany", 2)
	fake.SetError("GetMany", nil)

	res := mustRead(t, c, k, ReadOpts{Checks: true})
	if got := res.Changes[0].Checks; got.Omitted || got.Rollup != forge.RollupFail {
		t.Fatalf("checks = %+v, want the refetched fail rollup", got)
	}
	wantChecksFetch(t, fake, 2)
}

func TestInvalidateListRefetchesWantedChecksOnce(t *testing.T) {
	for _, list := range []forge.Key{forge.RepoOpen(repoA), forge.ByBranch(repoA, "feat")} {
		t.Run(list.String(), func(t *testing.T) {
			c, clk, fake := newTestCache(t)
			ch := withBranch(withSHA(openChange(repoA, 1), "a"), "feat")
			fake.SetChanges(repoA, []forge.Change{ch})
			fake.SetProbe(repoA, false)
			mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{Checks: true})
			mustRead(t, c, list, ReadOpts{})
			ticksFor(c, clk, time.Second, 3*time.Minute)

			probes, before := fake.Calls("Probe"), fake.Calls("GetMany")
			mustInvalidate(t, c, list)
			ticksFor(c, clk, time.Second, 5*time.Minute)
			wantChecksFetch(t, fake, before)
			if got := fake.Calls("Probe") - probes; got > 3 {
				t.Fatalf("probes in the 5m after Invalidate = %d, want at most 3", got)
			}
		})
	}
}

func TestInvalidateByBranchStalesConversationWithoutListRead(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{withBranch(convChange(1, "a", convT0), "feature")})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	wantCalls(t, fake, "Conversations", 1)

	mustInvalidate(t, c, forge.ByBranch(repoA, "feature"))
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	wantCalls(t, fake, "Conversations", 2)
}
