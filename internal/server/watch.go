package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/cache"
)

var watchableTypes = []forge.EventType{
	forge.EventChecksStarted, forge.EventChecksCompleted, forge.EventReviewSubmitted,
	forge.EventReviewDecisionChanged, forge.EventStateChanged, forge.EventDraftChanged,
	forge.EventHeadChanged, forge.EventMergeableChanged,
}

var (
	refTypes = []forge.EventType{
		forge.EventRefChecksStarted, forge.EventRefChecksCompleted,
		forge.EventRunCreated, forge.EventRunCompleted,
	}
	runTypes = []forge.EventType{forge.EventRunCompleted}
)

func isRunEvent(t forge.EventType) bool {
	return t == forge.EventRunCreated || t == forge.EventRunCompleted
}

// watch streams NDJSON, one forge.ChangeEvent per line, until the client
// leaves or the cache drops a subscriber that fell behind.
func (s *server) watch(w http.ResponseWriter, r *http.Request) {
	// r.URL.Query drops a pair that fails to parse, which would turn a bad
	// ref into an absent one and widen the watch to every PR in the repo.
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, badf("invalid query parameters"))
		return
	}
	repo, err := repoParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	f := cache.Filter{Repo: repo}
	if v := q.Get("number"); v != "" {
		if f.Number, err = strconv.Atoi(v); err != nil || f.Number <= 0 {
			writeError(w, badf("invalid number %q", v))
			return
		}
	}

	if q.Has("ref") {
		f.Ref = q.Get("ref")
		if forge.NormalizeRef(f.Ref) == "" {
			writeError(w, badf("invalid ref %q", f.Ref))
			return
		}
	}
	if v := q.Get("run"); v != "" {
		if f.RunID, err = strconv.ParseInt(v, 10, 64); err != nil || f.RunID <= 0 {
			writeError(w, badf("invalid run %q", v))
			return
		}
	}
	target, allowed := "pr", watchableTypes
	switch {
	case (f.Number != 0 && f.Ref != "") || (f.Number != 0 && f.RunID != 0) || (f.Ref != "" && f.RunID != 0):
		writeError(w, badf("number, ref and run are mutually exclusive"))
		return
	case f.Ref != "":
		target, allowed = "ref", refTypes
	case f.RunID != 0:
		target, allowed = "run", runTypes
	}

	if v := q.Get("types"); v != "" {
		for name := range strings.SplitSeq(v, ",") {
			t := forge.EventType(name)
			switch {
			case !slices.Contains(watchableTypes, t) && !slices.Contains(refTypes, t):
				writeError(w, badf("unknown event type %q", name))
				return
			case !slices.Contains(allowed, t):
				writeError(w, badf("event type %q does not apply to this target", name))
				return
			}
			f.Types = append(f.Types, t)
		}
	}
	if f.Ref != "" && !forge.IsBranchName(forge.NormalizeRef(f.Ref)) && len(f.Types) > 0 && slices.IndexFunc(f.Types, func(t forge.EventType) bool { return !isRunEvent(t) }) < 0 {
		writeError(w, badf("run events need a branch ref"))
		return
	}
	if v := q.Get("since"); v != "" {
		if f.Since, err = strconv.ParseUint(v, 10, 64); err != nil {
			writeError(w, badf("invalid since %q", v))
			return
		}
		f.HasSince = true
	}

	events, cancel, err := s.c.Subscribe(f)
	if errors.Is(err, cache.ErrNoTarget) {
		err = badf("%v", err)
	}
	if err != nil {
		writeError(w, err)
		return
	}
	defer cancel()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("X-Forged-Target", target)
	w.WriteHeader(http.StatusOK)
	enc := json.NewEncoder(w)
	flusher := http.NewResponseController(w)
	// Headers go out now so the client's request returns before the first event.
	if flusher.Flush() != nil {
		return
	}
	send := func(ev forge.ChangeEvent) bool {
		if enc.Encode(ev) != nil {
			return false
		}
		return flusher.Flush() == nil
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.closing:
			return
		case ev, ok := <-events:
			if !ok || !send(ev) {
				return
			}
		}
	}
}
