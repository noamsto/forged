package cache

import (
	"slices"
	"time"

	"github.com/noamsto/forged/forge"
)

type runBaseEntry struct {
	status           string
	attempt          int
	wroteStart       time.Time
	announced        bool
	completedAttempt int
}

type runsEntryState struct {
	hadList bool
	ids     map[int64]int // per run of the last store, the attempt it held completed (0 if not completed)
	oldest  time.Time
}

// diffRuns folds one store of runs (a list when list is true, else a single
// run) into the repo's cache-wide base and returns the events it causes. Every
// run is announced created at most once and completed at most once per
// attempt, however many entries (lists, single runs) observe it. An entry's
// first store only seeds, unless it completes a run the base held unfinished,
// and an entry never announces a completion its last store already held.
// Callers hold c.mu.
func diffRuns(repo forge.RepoRef, prev runsEntryState, base map[int64]runBaseEntry, cur []forge.Run, start time.Time, list bool) ([]forge.ChangeEvent, runsEntryState) {
	var evs []forge.ChangeEvent
	emit := func(typ forge.EventType, r forge.Run, old, new string) {
		evs = append(evs, forge.ChangeEvent{
			Type: typ, Repo: repo, URL: r.URL, Old: old, New: new,
			Ref: r.Branch, SHA: r.SHA, RunID: r.ID,
		})
	}
	// cur is newest-first; walking it backwards keeps events chronological.
	for _, r := range slices.Backward(cur) {
		b, seen := base[r.ID]
		seed := !prev.hadList
		held, inPrev := prev.ids[r.ID]
		// A run missing from the last store and older than all of it re-entered
		// the window from history.
		historical := !inPrev && len(prev.ids) > 0 && r.CreatedAt.Before(prev.oldest)

		prevStatus := b.status
		heldUnfinished := seen && b.status != "completed" && b.attempt <= r.Attempt
		// A store fetched before the last write, or a lagging copy of the same
		// attempt, never moves the state backwards.
		if !seen || !start.Before(b.wroteStart) &&
			(r.Attempt > b.attempt || r.Attempt == b.attempt && (b.status != "completed" || r.Status == "completed")) {
			b.status, b.attempt, b.wroteStart = r.Status, r.Attempt, start
		}
		current := r.Attempt >= b.attempt

		created := list && !seed && !inPrev && !historical && !b.announced
		if created {
			emit(forge.EventRunCreated, r, "", r.Status)
			b.announced = true
			prevStatus = ""
		}
		if (!seed || heldUnfinished) && !historical && current && r.IsCompleted() && b.completedAttempt < r.Attempt && held != r.Attempt {
			emit(forge.EventRunCompleted, r, prevStatus, r.Conclusion)
			b.completedAttempt = r.Attempt
		}
		base[r.ID] = b
	}
	next := runsEntryState{hadList: true, ids: make(map[int64]int, len(cur))}
	for _, r := range cur {
		if r.IsCompleted() {
			next.ids[r.ID] = r.Attempt
		} else {
			next.ids[r.ID] = 0
		}
		if next.oldest.IsZero() || r.CreatedAt.Before(next.oldest) {
			next.oldest = r.CreatedAt
		}
	}
	return evs, next
}
