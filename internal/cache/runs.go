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
	ids     map[int64]bool
	oldest  time.Time
}

// diffRuns folds one store of runs (a list when list is true, else a single
// run) into the repo's cache-wide base and returns the events it causes. Every
// run is announced created at most once and completed at most once per
// attempt, however many entries (lists, single runs) observe it. A first list
// store and a single-run store of an unseen run only seed the base. Callers
// hold c.mu.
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
		seed := list && !prev.hadList || !list && !seen

		prevStatus := b.status
		// A store fetched before the last write, or a lagging copy of the same
		// attempt, never moves the state backwards.
		if !seen || !start.Before(b.wroteStart) &&
			(r.Attempt > b.attempt || r.Attempt == b.attempt && (b.status != "completed" || r.Status == "completed")) {
			b.status, b.attempt, b.wroteStart = r.Status, r.Attempt, start
		}
		current := r.Attempt >= b.attempt

		created := list && !seed && !prev.ids[r.ID] && !b.announced &&
			(len(prev.ids) == 0 || !r.CreatedAt.Before(prev.oldest))
		if created {
			emit(forge.EventRunCreated, r, "", r.Status)
			b.announced = true
			prevStatus = ""
		}
		if !seed && current && r.IsCompleted() && b.completedAttempt < r.Attempt {
			emit(forge.EventRunCompleted, r, prevStatus, r.Conclusion)
			b.completedAttempt = r.Attempt
		}
		base[r.ID] = b
	}
	if !list {
		return evs, prev
	}
	next := runsEntryState{hadList: true, ids: make(map[int64]bool, len(cur))}
	for _, r := range cur {
		next.ids[r.ID] = true
		if next.oldest.IsZero() || r.CreatedAt.Before(next.oldest) {
			next.oldest = r.CreatedAt
		}
	}
	return evs, next
}
