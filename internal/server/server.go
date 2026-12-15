// Package server exposes the cache over HTTP+JSON.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/cache"
)

type server struct {
	c       *cache.Cache
	version string
	closing chan struct{}
	once    sync.Once
}

// Handler is the daemon's HTTP handler.
type Handler struct {
	http.Handler
	s *server
}

// EndWatches ends every open watch stream and any started later, leaving other
// in-flight requests to finish. It is safe to call more than once.
func (h *Handler) EndWatches() { h.s.once.Do(func() { close(h.s.closing) }) }

func New(c *cache.Cache, version string) *Handler {
	s := &server{c: c, version: version, closing: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/changes", s.changes)
	mux.HandleFunc("GET /v1/change", s.change)
	mux.HandleFunc("GET /v1/search", s.search)
	mux.HandleFunc("POST /v1/invalidate", s.invalidate)
	mux.HandleFunc("GET /v1/status", s.status)
	mux.HandleFunc("GET /v1/watch", s.watch)
	mux.HandleFunc("GET /v1/ref-checks", s.refChecks)
	mux.HandleFunc("GET /v1/runs", s.runs)
	mux.HandleFunc("GET /v1/run", s.run)
	mux.HandleFunc("GET /v1/job", s.job)
	return &Handler{Handler: mux, s: s}
}

const (
	defaultSearchLimit = 30
	maxSearchLimit     = 100
	maxRunsLimit       = 100
	// maxConversationChanges bounds include=conversation: it costs one
	// conversation fetch per change.
	maxConversationChanges = 50
	// maxCommitsChanges bounds include=commits: it costs one commits fetch per
	// change, like conversation.
	maxCommitsChanges = 50
)

type badRequest struct{ error }

func badf(format string, a ...any) error { return badRequest{fmt.Errorf(format, a...)} }

// parseQuery reads r's query string. r.URL.Query drops a pair that fails to
// parse (a bad escape or a bare ";"), which would turn a malformed parameter
// into an absent one and widen the read to its default.
func parseQuery(r *http.Request) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, badf("invalid query parameters")
	}
	return q, nil
}

type response struct {
	Changes   []forge.Change `json:"changes"`
	FetchedAt time.Time      `json:"fetchedAt"`
	Negative  bool           `json:"negative"`
	// Author is the login the list was filtered by, so a client can tell a
	// daemon that ignored the author parameter from one that applied it.
	Author string `json:"author,omitempty"`
}

// listQuery is the validated query of GET /v1/changes.
type listQuery struct {
	head, author string
	state        string
	limit        int
	selects      bool // state or limit was given
	include
}

func parseListQuery(q url.Values) (listQuery, error) {
	lq := listQuery{head: q.Get("head"), author: q.Get("author"), state: q.Get("state"), limit: math.MaxInt}
	switch lq.state {
	case "open", "closed", "merged", "all":
		lq.selects = true
	case "":
		lq.state = "all"
		if lq.head == "" {
			lq.state = "open"
		}
	default:
		return lq, badf("invalid state %q", lq.state)
	}
	if lq.head == "" && lq.state != "open" {
		return lq, badf("state %q needs head", lq.state)
	}
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || !validLimit(n) {
			return lq, badf("invalid limit %q", v)
		}
		lq.limit, lq.selects = n, true
	}
	var err error
	lq.include, err = includeParam(q)
	return lq, err
}

type include struct{ conversation, checks, commits bool }

// includeParam parses include, a comma list of "conversation", "checks" and
// "commits".
func includeParam(q url.Values) (include, error) {
	var inc include
	v := q.Get("include")
	if v == "" {
		return inc, nil
	}
	for part := range strings.SplitSeq(v, ",") {
		switch part {
		case "conversation":
			inc.conversation = true
		case "checks":
			inc.checks = true
		case "commits":
			inc.commits = true
		default:
			return include{}, badf("invalid include %q", part)
		}
	}
	return inc, nil
}

func (s *server) changes(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, err := repoParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	lq, err := parseListQuery(q)
	if err != nil {
		writeError(w, err)
		return
	}
	opts, err := readOpts(q)
	if err != nil {
		writeError(w, err)
		return
	}
	opts.Checks = lq.checks
	k := forge.RepoOpen(repo)
	if lq.head != "" {
		k = forge.ByBranch(repo, lq.head)
	}
	res, err := s.c.Read(r.Context(), k, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	out := response{FetchedAt: res.FetchedAt, Negative: res.Negative}
	changes := res.Changes
	if lq.author != "" {
		// Without head the list is the provider's open list, capped at its own
		// bound; with head it is that branch's changes in every state.
		if out.Author, err = s.resolveAuthor(r.Context(), repo, lq.author); err != nil {
			writeError(w, err)
			return
		}
		changes = byAuthor(changes, out.Author)
	}
	if lq.selects {
		changes = forge.SelectChanges(changes, lq.state, lq.limit)
	}
	if lq.conversation {
		if len(changes) > maxConversationChanges {
			writeError(w, badf("too many changes for include=conversation: %d, at most %d", len(changes), maxConversationChanges))
			return
		}
		if changes, err = s.withConversations(r.Context(), changes, opts); err != nil {
			writeError(w, err)
			return
		}
	}
	if lq.commits {
		if len(changes) > maxCommitsChanges {
			writeError(w, badf("too many changes for include=commits: %d, at most %d", len(changes), maxCommitsChanges))
			return
		}
		if changes, err = s.withCommits(r.Context(), changes, opts); err != nil {
			writeError(w, err)
			return
		}
	}
	out.Changes = nonNil(changes)
	writeJSON(w, http.StatusOK, out)
}

func (s *server) resolveAuthor(ctx context.Context, repo forge.RepoRef, author string) (string, error) {
	if author != "@me" {
		return author, nil
	}
	return s.c.Viewer(ctx, repo)
}

func byAuthor(cs []forge.Change, login string) []forge.Change {
	out := make([]forge.Change, 0, len(cs))
	for _, c := range cs {
		if strings.EqualFold(c.Author.Login, login) {
			out = append(out, c)
		}
	}
	return out
}

// changeRefs is cs as a ref list, in the same order.
func changeRefs(cs []forge.Change) []forge.ChangeRef {
	refs := make([]forge.ChangeRef, len(cs))
	for i, c := range cs {
		refs[i] = forge.ChangeRef{Repo: c.Repo, Number: c.Number}
	}
	return refs
}

// attached reports whether got answers refs positionally, which is the promise
// ReadConversations and ReadCommits make. The copy back is positional, so a
// cache that answered otherwise would attach one change's data to another; that
// is a bug to report, not data to serve.
func attached(got []forge.Change, refs []forge.ChangeRef, what string) error {
	if len(got) != len(refs) {
		return fmt.Errorf("include=%s: %d changes for %d", what, len(got), len(refs))
	}
	for i, ref := range refs {
		if got[i].Repo != ref.Repo || got[i].Number != ref.Number {
			return fmt.Errorf("include=%s: %s#%d at %d, want %s#%d", what,
				got[i].Repo, got[i].Number, i, ref.Repo, ref.Number)
		}
	}
	return nil
}

// withConversations returns cs with their conversations attached. It attaches
// rather than replaces: ReadConversations rebuilds the changes from the cache,
// and that copy carries no other include, so returning it would silently drop
// what an earlier include had added.
func (s *server) withConversations(ctx context.Context, cs []forge.Change, o cache.ReadOpts) ([]forge.Change, error) {
	if len(cs) == 0 {
		return cs, nil
	}
	refs := changeRefs(cs)
	got, err := s.c.ReadConversations(ctx, refs, o)
	if err != nil {
		return nil, err
	}
	if err := attached(got, refs, "conversation"); err != nil {
		return nil, err
	}
	for i := range cs {
		cs[i].Conversation = got[i].Conversation
	}
	return cs, nil
}

// withCommits returns cs with their commits attached, never a nil list: the
// attached value the handler hands on tells "no commits" from "not fetched":
// an empty list goes out as [] (omitzero drops only nil), while an omitted one
// means a daemon that predates include=commits. Like withConversations it attaches to cs rather than returning
// the cache's own copy, so it composes with the other includes.
func (s *server) withCommits(ctx context.Context, cs []forge.Change, o cache.ReadOpts) ([]forge.Change, error) {
	if len(cs) == 0 {
		return cs, nil
	}
	refs := changeRefs(cs)
	got, err := s.c.ReadCommits(ctx, refs, o)
	if err != nil {
		return nil, err
	}
	if err := attached(got, refs, "commits"); err != nil {
		return nil, err
	}
	for i := range cs {
		if got[i].Commits == nil {
			cs[i].Commits = []forge.Commit{}
			continue
		}
		cs[i].Commits = got[i].Commits
	}
	return cs, nil
}

func (s *server) change(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, err := repoParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	n, err := strconv.Atoi(q.Get("number"))
	if err != nil {
		writeError(w, badf("invalid number %q", q.Get("number")))
		return
	}
	if !validNumber(n) {
		writeError(w, badf("invalid number %q", q.Get("number")))
		return
	}
	inc, err := includeParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	s.read(w, r, q, forge.ChangeKey(repo, n), inc)
}

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	fg, query := q.Get("forge"), q.Get("q")
	if fg == "" || query == "" {
		writeError(w, badf("forge and q are required"))
		return
	}
	inc, err := includeParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	if inc.conversation {
		writeError(w, badf("include=conversation is not supported on search"))
		return
	}
	if inc.commits {
		writeError(w, badf("include=commits is not supported on search"))
		return
	}
	limit := defaultSearchLimit
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || !validLimit(limit) {
			writeError(w, badf("invalid limit %q", v))
			return
		}
	}
	s.read(w, r, q, forge.Query(fg, query, limit), inc)
}

func (s *server) read(w http.ResponseWriter, r *http.Request, q url.Values, k forge.Key, inc include) {
	opts, err := readOpts(q)
	if err != nil {
		writeError(w, err)
		return
	}
	opts.Checks = inc.checks
	res, err := s.c.Read(r.Context(), k, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	changes := res.Changes
	if inc.conversation {
		if changes, err = s.withConversations(r.Context(), changes, opts); err != nil {
			writeError(w, err)
			return
		}
	}
	if inc.commits {
		if changes, err = s.withCommits(r.Context(), changes, opts); err != nil {
			writeError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, response{Changes: nonNil(changes), FetchedAt: res.FetchedAt, Negative: res.Negative})
}

func (s *server) invalidate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key forge.Key `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, badf("invalid body: %v", err))
		return
	}
	if err := validateKey(body.Key); err != nil {
		writeError(w, err)
		return
	}
	if body.Key.Kind == forge.KindRuns {
		body.Key.Branch = forge.NormalizeRef(body.Key.Branch)
	}
	if err := s.c.Invalidate(r.Context(), body.Key); err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct{}{})
}

func (s *server) refChecks(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, err := repoParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	ref := q.Get("ref")
	if ref == "" {
		writeError(w, badf("ref is required"))
		return
	}
	if forge.NormalizeRef(ref) == "" {
		writeError(w, badf("invalid ref %q", ref))
		return
	}
	opts, err := readOpts(q)
	if err != nil {
		writeError(w, err)
		return
	}
	rc, fetchedAt, err := s.c.ReadRefChecks(r.Context(), repo, ref, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ref": rc.Ref, "sha": rc.SHA, "checks": rc.Checks, "fetchedAt": fetchedAt})
}

func (s *server) runs(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, err := repoParam(q)
	if err != nil {
		writeError(w, err)
		return
	}
	limit := maxRunsLimit
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > maxRunsLimit {
			writeError(w, badf("invalid limit %q", v))
			return
		}
	}
	opts, err := readOpts(q)
	if err != nil {
		writeError(w, err)
		return
	}
	// An absent branch means the whole repo; a present one that normalises to
	// empty (branch=, branch=refs/heads/) must not widen to repo-wide.
	branch := q.Get("branch")
	if q.Has("branch") {
		if branch = forge.NormalizeRef(branch); branch == "" {
			writeError(w, badf("invalid branch %q", q.Get("branch")))
			return
		}
	}
	list, fetchedAt, err := s.c.ReadRuns(r.Context(), repo, branch, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	runs := list.Runs
	if runs == nil {
		runs = []forge.Run{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs[:min(limit, len(runs))], "truncated": list.Truncated, "fetchedAt": fetchedAt})
}

func (s *server) run(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, id, opts, err := idRead(q)
	if err != nil {
		writeError(w, err)
		return
	}
	run, fetchedAt, err := s.c.ReadRun(r.Context(), repo, id, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "fetchedAt": fetchedAt})
}

func (s *server) job(w http.ResponseWriter, r *http.Request) {
	q, err := parseQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	repo, id, opts, err := idRead(q)
	if err != nil {
		writeError(w, err)
		return
	}
	job, fetchedAt, err := s.c.ReadJob(r.Context(), repo, id, opts)
	if err != nil {
		writeError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": job, "fetchedAt": fetchedAt})
}

// idRead parses the params shared by the single run and job reads.
func idRead(q url.Values) (forge.RepoRef, int64, cache.ReadOpts, error) {
	repo, err := repoParam(q)
	if err != nil {
		return repo, 0, cache.ReadOpts{}, err
	}
	id, err := strconv.ParseInt(q.Get("id"), 10, 64)
	if err != nil || id < 1 {
		return repo, 0, cache.ReadOpts{}, badf("invalid id %q", q.Get("id"))
	}
	opts, err := readOpts(q)
	return repo, id, opts, err
}

func (s *server) status(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"version": s.version, "stats": s.c.Stats()})
}

func validNumber(n int) bool { return n >= 1 && n <= math.MaxInt32 }

func validLimit(n int) bool { return n >= 1 && n <= maxSearchLimit }

func validateKey(k forge.Key) error {
	switch k.Kind {
	case forge.KindRepoOpen, forge.KindChange, forge.KindByBranch,
		forge.KindRefChecks, forge.KindRuns, forge.KindRun, forge.KindJob:
		if k.Repo.Owner == "" || k.Repo.Name == "" {
			return badf("key needs repo owner and name")
		}
	case forge.KindQuery:
		if k.Repo.Forge == "" || k.Query == "" || !validLimit(k.Limit) {
			return badf("query key needs forge, query and limit 1..%d", maxSearchLimit)
		}
	default:
		return badf("unknown key kind %q", k.Kind)
	}
	if k.Kind == forge.KindChange && !validNumber(k.Number) {
		return badf("invalid change number %d", k.Number)
	}
	if k.Kind == forge.KindByBranch && k.Branch == "" {
		return badf("by-branch key needs a branch")
	}
	if k.Kind == forge.KindRefChecks && forge.NormalizeRef(k.Ref) == "" {
		return badf("ref-checks key needs a ref")
	}
	if (k.Kind == forge.KindRun || k.Kind == forge.KindJob) && k.ID < 1 {
		return badf("invalid %s id %d", k.Kind, k.ID)
	}
	return nil
}

func repoParam(q url.Values) (forge.RepoRef, error) {
	repo, err := forge.ParseRepo(q.Get("repo"))
	if err != nil {
		return forge.RepoRef{}, badRequest{err}
	}
	return repo, nil
}

func readOpts(q url.Values) (cache.ReadOpts, error) {
	o := cache.ReadOpts{Focus: q.Get("focus") == "1"}
	v := q.Get("max_age")
	if v == "" {
		return o, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		secs, serr := strconv.Atoi(v)
		if serr != nil {
			return o, badf("invalid max_age %q", v)
		}
		d = time.Duration(secs) * time.Second
	}
	o.MaxAge, o.MaxAgeSet = d, true
	return o, nil
}

func nonNil(c []forge.Change) []forge.Change {
	if c == nil {
		return []forge.Change{}
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	var br badRequest
	switch {
	case errors.As(err, &br):
		status = http.StatusBadRequest
	case errors.Is(err, forge.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, forge.ErrUnsupported):
		status = http.StatusNotImplemented
	}
	writeJSON(w, status, map[string]string{"error": strings.TrimSpace(err.Error())})
}
