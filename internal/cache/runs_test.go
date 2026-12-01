package cache

import (
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

var (
	runsRepo = forge.RepoRef{Host: "github.com", Owner: "o", Name: "r"}
	runsT0   = time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
)

func testRun(id int64, status, conclusion string, attempt int, created time.Time) forge.Run {
	return forge.Run{
		ID: id, Status: status, Conclusion: conclusion, Attempt: attempt,
		Branch: "main", SHA: "sha", URL: "https://example.test/run", CreatedAt: created,
	}
}

func listState(oldest time.Time, ids ...int64) runsEntryState {
	m := make(map[int64]int, len(ids))
	for _, id := range ids {
		m[id] = 0
	}
	return runsEntryState{hadList: true, ids: m, oldest: oldest}
}

func eventTypes(evs []forge.ChangeEvent) []forge.EventType {
	out := make([]forge.EventType, len(evs))
	for i, ev := range evs {
		out[i] = ev.Type
	}
	return out
}

func wantTypes(t *testing.T, evs []forge.ChangeEvent, want ...forge.EventType) {
	t.Helper()
	got := eventTypes(evs)
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
}

func wantEvent(t *testing.T, ev forge.ChangeEvent, typ forge.EventType, old, new string) {
	t.Helper()
	if ev.Type != typ || ev.Old != old || ev.New != new {
		t.Fatalf("event = %s %q->%q, want %s %q->%q", ev.Type, ev.Old, ev.New, typ, old, new)
	}
}

func wantBase(t *testing.T, base map[int64]runBaseEntry, id int64, want runBaseEntry) {
	t.Helper()
	got := base[id]
	if got != want {
		t.Errorf("base[%d] = %+v, want %+v", id, got, want)
	}
}

func TestDiffRuns(t *testing.T) {
	const x = int64(7)
	t1, t2, t3 := runsT0.Add(time.Hour), runsT0.Add(2*time.Hour), runsT0.Add(3*time.Hour)

	t.Run("1 list first store is silent", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		evs, st := diffRuns(runsRepo, runsEntryState{}, base, []forge.Run{testRun(x, "completed", "success", 1, runsT0)}, t1, true)
		wantTypes(t, evs)
		wantBase(t, base, x, runBaseEntry{status: "completed", attempt: 1, wroteStart: t1})
		if !st.hadList || st.ids[x] != 1 {
			t.Fatalf("state = %+v, want hadList with X completed at attempt 1", st)
		}
	})

	t.Run("2 created for in_progress run absent from baseline", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		prev := listState(runsT0, 1)
		evs, st := diffRuns(runsRepo, prev, base, []forge.Run{testRun(x, "in_progress", "", 1, t1)}, t2, true)
		wantTypes(t, evs, forge.EventRunCreated)
		wantEvent(t, evs[0], forge.EventRunCreated, "", "in_progress")
		if evs[0].RunID != x || evs[0].Ref != "main" || evs[0].SHA != "sha" || evs[0].URL != "https://example.test/run" || evs[0].Repo != runsRepo || evs[0].Number != 0 {
			t.Fatalf("event fields = %+v", evs[0])
		}
		wantBase(t, base, x, runBaseEntry{status: "in_progress", attempt: 1, wroteStart: t2, announced: true})
		if held, ok := st.ids[x]; !ok || held != 0 {
			t.Fatalf("state ids = %v, want X not completed", st.ids)
		}
	})

	t.Run("3 created then completed for absent to completed", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		evs, _ := diffRuns(runsRepo, listState(runsT0, 1), base, []forge.Run{testRun(x, "completed", "success", 1, t1)}, t2, true)
		wantTypes(t, evs, forge.EventRunCreated, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCreated, "", "completed")
		wantEvent(t, evs[1], forge.EventRunCompleted, "", "success")
		wantBase(t, base, x, runBaseEntry{status: "completed", attempt: 1, wroteStart: t2, announced: true, completedAttempt: 1})
	})

	t.Run("4 completed after in_progress in prev list", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "in_progress", attempt: 1, wroteStart: t1, announced: true}}
		evs, _ := diffRuns(runsRepo, listState(runsT0, x), base, []forge.Run{testRun(x, "completed", "failure", 1, runsT0)}, t2, true)
		wantTypes(t, evs, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCompleted, "in_progress", "failure")
		wantBase(t, base, x, runBaseEntry{status: "completed", attempt: 1, wroteStart: t2, announced: true, completedAttempt: 1})
	})

	t.Run("5 repeated store is silent", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "in_progress", attempt: 1, wroteStart: t1, announced: true}}
		cur := []forge.Run{testRun(x, "completed", "success", 1, runsT0)}
		_, st := diffRuns(runsRepo, listState(runsT0, x), base, cur, t2, true)
		evs, _ := diffRuns(runsRepo, st, base, cur, t3, true)
		wantTypes(t, evs)
	})

	t.Run("6 announced cache-wide but absent from this list", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "in_progress", attempt: 1, wroteStart: t1, announced: true}}
		evs, _ := diffRuns(runsRepo, listState(runsT0, 1), base, []forge.Run{testRun(x, "completed", "success", 1, t1)}, t2, true)
		wantTypes(t, evs, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCompleted, "in_progress", "success")
	})

	t.Run("7 older than prev oldest is not created", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		evs, _ := diffRuns(runsRepo, listState(t2, 1), base, []forge.Run{testRun(x, "in_progress", "", 1, t1)}, t3, true)
		wantTypes(t, evs)
	})

	t.Run("8 empty prev list has no age cutoff", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		evs, _ := diffRuns(runsRepo, runsEntryState{hadList: true}, base, []forge.Run{testRun(x, "in_progress", "", 1, runsT0.Add(-24*time.Hour))}, t1, true)
		wantTypes(t, evs, forge.EventRunCreated)
	})

	t.Run("9 single-run first store is silent then completes once", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		evs, st := diffRuns(runsRepo, runsEntryState{}, base, []forge.Run{testRun(x, "in_progress", "", 1, runsT0)}, t1, false)
		wantTypes(t, evs)
		wantBase(t, base, x, runBaseEntry{status: "in_progress", attempt: 1, wroteStart: t1})

		cur := []forge.Run{testRun(x, "completed", "success", 1, runsT0)}
		evs, st = diffRuns(runsRepo, st, base, cur, t2, false)
		wantTypes(t, evs, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCompleted, "in_progress", "success")
		evs, _ = diffRuns(runsRepo, st, base, cur, t3, false)
		wantTypes(t, evs)
	})

	t.Run("10 lagging in_progress after completed", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "completed", attempt: 1, wroteStart: t1, announced: true, completedAttempt: 1}}
		evs, _ := diffRuns(runsRepo, listState(runsT0, x), base, []forge.Run{testRun(x, "in_progress", "", 1, runsT0)}, t2, true)
		wantTypes(t, evs)
		wantBase(t, base, x, runBaseEntry{status: "completed", attempt: 1, wroteStart: t1, announced: true, completedAttempt: 1})
	})

	t.Run("10 lower attempt completion is not announced", func(t *testing.T) {
		held := runBaseEntry{status: "in_progress", attempt: 2, wroteStart: t1, announced: true}
		cur := []forge.Run{testRun(x, "completed", "success", 1, runsT0)}

		base := map[int64]runBaseEntry{x: held}
		evs, _ := diffRuns(runsRepo, listState(runsT0, x), base, cur, t2, true)
		wantTypes(t, evs)
		wantBase(t, base, x, held)

		base = map[int64]runBaseEntry{x: held}
		evs, _ = diffRuns(runsRepo, runsEntryState{}, base, cur, t2, false)
		wantTypes(t, evs)
		wantBase(t, base, x, held)
	})

	t.Run("11 higher attempt reopens then completes again", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "completed", attempt: 1, wroteStart: t1, announced: true, completedAttempt: 1}}
		prev := listState(runsT0, x)
		evs, prev := diffRuns(runsRepo, prev, base, []forge.Run{testRun(x, "in_progress", "", 2, runsT0)}, t2, true)
		wantTypes(t, evs)
		wantBase(t, base, x, runBaseEntry{status: "in_progress", attempt: 2, wroteStart: t2, announced: true, completedAttempt: 1})

		evs, _ = diffRuns(runsRepo, prev, base, []forge.Run{testRun(x, "completed", "failure", 2, runsT0)}, t3, true)
		wantTypes(t, evs, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCompleted, "in_progress", "failure")
		wantBase(t, base, x, runBaseEntry{status: "completed", attempt: 2, wroteStart: t3, announced: true, completedAttempt: 2})
	})

	t.Run("12 stale start keeps state but still announces", func(t *testing.T) {
		held := runBaseEntry{status: "queued", attempt: 1, wroteStart: t3}
		base := map[int64]runBaseEntry{x: held}
		evs, _ := diffRuns(runsRepo, listState(runsT0, 1), base, []forge.Run{testRun(x, "in_progress", "", 1, t1)}, t2, true)
		wantTypes(t, evs, forge.EventRunCreated)
		wantEvent(t, evs[0], forge.EventRunCreated, "", "in_progress")
		held.announced = true
		wantBase(t, base, x, held)
	})

	t.Run("13 seeded list of completed runs stored again is silent", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		cur := []forge.Run{testRun(x+1, "completed", "success", 1, t1), testRun(x, "completed", "failure", 1, runsT0)}
		_, st := diffRuns(runsRepo, runsEntryState{}, base, cur, t1, true)
		evs, _ := diffRuns(runsRepo, st, base, cur, t2, true)
		wantTypes(t, evs)
	})

	t.Run("14 seeded completed single run stored again is silent", func(t *testing.T) {
		base := map[int64]runBaseEntry{}
		cur := []forge.Run{testRun(x, "completed", "success", 1, runsT0)}
		_, st := diffRuns(runsRepo, runsEntryState{}, base, cur, t1, false)
		evs, _ := diffRuns(runsRepo, st, base, cur, t2, false)
		wantTypes(t, evs)
	})

	t.Run("15 completed run re-entering from history is not announced", func(t *testing.T) {
		held := runBaseEntry{status: "in_progress", attempt: 1, wroteStart: t1, announced: true}
		base := map[int64]runBaseEntry{x: held}
		evs, _ := diffRuns(runsRepo, listState(t2, 1), base, []forge.Run{testRun(x, "completed", "success", 1, t1)}, t3, true)
		wantTypes(t, evs)
	})

	t.Run("16 single-run first store completing a run the base held unfinished", func(t *testing.T) {
		base := map[int64]runBaseEntry{x: {status: "in_progress", attempt: 1, wroteStart: t1, announced: true}}
		evs, _ := diffRuns(runsRepo, runsEntryState{}, base, []forge.Run{testRun(x, "completed", "success", 1, runsT0)}, t2, false)
		wantTypes(t, evs, forge.EventRunCompleted)
		wantEvent(t, evs[0], forge.EventRunCompleted, "in_progress", "success")
	})
}
