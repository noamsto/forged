// Package forgetest provides a scripted forge.Provider for tests.
package forgetest

import (
	"context"
	"slices"
	"sync"

	"github.com/noamsto/forged/forge"
)

// maxRuns is the most runs ActionsProvider.Runs returns.
const maxRuns = 100

// Fake is a forge.Provider whose "remote truth" is set by the test. Safe for
// concurrent use.
type Fake struct {
	mu          sync.Mutex
	changes     map[forge.RepoRef][]forge.Change
	search      map[string][]forge.Change
	probe       map[forge.RepoRef]bool
	failRepo    map[forge.RepoRef]error
	failAll     error
	failFn      map[string]error
	calls       map[string]int
	refs        [][]forge.ChangeRef
	opts        []forge.FetchOptions
	convs       map[forge.ChangeRef]forge.Conversation
	convRefs    [][]forge.ChangeRef
	commits     map[forge.ChangeRef][]forge.Commit
	commitRefs  [][]forge.ChangeRef
	viewer      string
	refChecks   map[forge.RepoRef]map[string]forge.RefChecks
	runs        map[forge.RepoRef][]forge.Run
	runOverride map[forge.RepoRef]map[int64]forge.Run
	jobs        map[forge.RepoRef]map[int64]forge.Job
	gate        chan struct{}
	entered     chan string
}

func New() *Fake {
	return &Fake{
		changes:  map[forge.RepoRef][]forge.Change{},
		search:   map[string][]forge.Change{},
		probe:    map[forge.RepoRef]bool{},
		failRepo: map[forge.RepoRef]error{},
		failFn:   map[string]error{},
		calls:    map[string]int{},
		convs:    map[forge.ChangeRef]forge.Conversation{},
		commits:  map[forge.ChangeRef][]forge.Commit{},
		entered:  make(chan string, 1024),

		refChecks:   map[forge.RepoRef]map[string]forge.RefChecks{},
		runs:        map[forge.RepoRef][]forge.Run{},
		runOverride: map[forge.RepoRef]map[int64]forge.Run{},
		jobs:        map[forge.RepoRef]map[int64]forge.Job{},
	}
}

func (f *Fake) SetChanges(r forge.RepoRef, cs []forge.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changes[r] = slices.Clone(cs)
}

var _ forge.ActionsProvider = (*Fake)(nil)

var _ forge.CommitsProvider = (*Fake)(nil)

func (f *Fake) SetRefChecks(r forge.RepoRef, ref string, rc forge.RefChecks) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refChecks[r] == nil {
		f.refChecks[r] = map[string]forge.RefChecks{}
	}
	f.refChecks[r][ref] = copyRefChecks(rc)
}

// SetRuns stores runs as given: newest first.
func (f *Fake) SetRuns(r forge.RepoRef, runs []forge.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[r] = slices.Clone(runs)
}

// SetRun sets what Run returns for run.ID, overriding the list so a test can
// make the list and single-run endpoints disagree.
func (f *Fake) SetRun(r forge.RepoRef, run forge.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runOverride[r] == nil {
		f.runOverride[r] = map[int64]forge.Run{}
	}
	f.runOverride[r][run.ID] = run
}

func (f *Fake) SetJob(r forge.RepoRef, job forge.Job) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.jobs[r] == nil {
		f.jobs[r] = map[int64]forge.Job{}
	}
	f.jobs[r][job.ID] = copyJob(job)
}

func (f *Fake) SetSearch(q string, cs []forge.Change) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.search[q] = slices.Clone(cs)
}

// SetConversation scripts the conversation Conversations returns for ref.
func (f *Fake) SetConversation(ref forge.ChangeRef, c forge.Conversation) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.convs[ref] = c
}

// SetCommits scripts the commits Commits returns for ref.
func (f *Fake) SetCommits(ref forge.ChangeRef, cs []forge.Commit) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commits[ref] = slices.Clone(cs)
}

// SetViewer scripts the login Viewer returns.
func (f *Fake) SetViewer(login string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.viewer = login
}

func (f *Fake) SetProbe(r forge.RepoRef, changed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.probe[r] = changed
}

// FailRepo makes every call touching r fail with err; GetMany reports it per
// ref instead of failing the whole call. A nil err clears it.
func (f *Fake) FailRepo(r forge.RepoRef, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.failRepo, r)
		return
	}
	f.failRepo[r] = err
}

// FailAll makes every method fail with err. A nil err clears it.
func (f *Fake) FailAll(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failAll = err
}

// SetError makes one method (e.g. "GetMany") fail the whole call with err. A
// nil err clears it.
func (f *Fake) SetError(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err == nil {
		delete(f.failFn, method)
		return
	}
	f.failFn[method] = err
}

func (f *Fake) Calls(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[method]
}

// GetManyRefs returns the refs of each GetMany call, each sorted by repo, number.
func (f *Fake) GetManyRefs() [][]forge.ChangeRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.refs)
}

// GetManyOptions returns the options of each GetMany call, index-aligned with GetManyRefs.
func (f *Fake) GetManyOptions() []forge.FetchOptions {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opts)
}

// ConversationRefs returns the refs of each Conversations call, each sorted by repo, number.
func (f *Fake) ConversationRefs() [][]forge.ChangeRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.convRefs)
}

// CommitsRefs returns the refs of each Commits call, each sorted by repo, number.
func (f *Fake) CommitsRefs() [][]forge.ChangeRef {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.commitRefs)
}

// Gate arms a gate: every call entered afterwards blocks until Release.
func (f *Fake) Gate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gate == nil {
		f.gate = make(chan struct{})
	}
}

// Release opens the gate, unblocking current and future calls.
func (f *Fake) Release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gate != nil {
		close(f.gate)
		f.gate = nil
	}
}

// Entered receives the method name at each call entry, before any gate blocks.
// It is buffered; entries beyond the buffer are dropped.
func (f *Fake) Entered() <-chan string { return f.entered }

// enter records the call and blocks on the gate. It returns the error that
// applies to the whole call, if any.
func (f *Fake) enter(ctx context.Context, method string) error {
	f.mu.Lock()
	f.calls[method]++
	gate := f.gate
	f.mu.Unlock()

	select {
	case f.entered <- method:
	default:
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failAll != nil {
		return f.failAll
	}
	return f.failFn[method]
}

func (f *Fake) Capabilities() forge.Capabilities {
	return forge.Capabilities{ConditionalRequests: true, MaxBatch: 50, MaxChecksBatch: 20}
}

func (f *Fake) ListOpen(ctx context.Context, r forge.RepoRef) ([]forge.Change, error) {
	if err := f.enter(ctx, "ListOpen"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return nil, err
	}
	var out []forge.Change
	for _, c := range f.changes[r] {
		if c.IsOpen() {
			out = append(out, light(c))
		}
	}
	slices.SortFunc(out, func(a, b forge.Change) int { return b.Number - a.Number })
	return out, nil
}

func (f *Fake) Get(ctx context.Context, r forge.RepoRef, number int) (forge.Change, error) {
	if err := f.enter(ctx, "Get"); err != nil {
		return forge.Change{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.Change{}, err
	}
	if c, ok := f.lookup(r, number); ok {
		return c, nil
	}
	return forge.Change{}, forge.ErrNotFound
}

func (f *Fake) GetMany(ctx context.Context, refs []forge.ChangeRef, o forge.FetchOptions) (map[forge.ChangeRef]forge.Fetched, error) {
	f.mu.Lock()
	f.refs = append(f.refs, sortedRefs(refs))
	f.opts = append(f.opts, o)
	f.mu.Unlock()

	if err := f.enter(ctx, "GetMany"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[forge.ChangeRef]forge.Fetched, len(refs))
	for _, ref := range refs {
		if err := f.failRepo[ref.Repo]; err != nil {
			out[ref] = forge.Fetched{Err: err}
			continue
		}
		if c, ok := f.lookup(ref.Repo, ref.Number); ok {
			if !o.Checks {
				c = light(c)
			}
			out[ref] = forge.Fetched{Change: c}
			continue
		}
		out[ref] = forge.Fetched{Err: forge.ErrNotFound}
	}
	return out, nil
}

// Conversations returns the scripted conversation per ref, empty when none
// was set; refs whose change is absent report ErrNotFound.
func (f *Fake) Conversations(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.ConversationResult, error) {
	f.mu.Lock()
	f.convRefs = append(f.convRefs, sortedRefs(refs))
	f.mu.Unlock()

	if err := f.enter(ctx, "Conversations"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[forge.ChangeRef]forge.ConversationResult, len(refs))
	for _, ref := range refs {
		if err := f.failRepo[ref.Repo]; err != nil {
			out[ref] = forge.ConversationResult{Err: err}
			continue
		}
		if _, ok := f.lookup(ref.Repo, ref.Number); !ok {
			out[ref] = forge.ConversationResult{Err: forge.ErrNotFound}
			continue
		}
		out[ref] = forge.ConversationResult{Conversation: f.convs[ref]}
	}
	return out, nil
}

// Commits returns the scripted commits per ref, nil for a ref never set so
// tests can tell "no commits" from "not scripted"; refs whose repo fails
// report that error per ref.
func (f *Fake) Commits(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.CommitsResult, error) {
	f.mu.Lock()
	f.commitRefs = append(f.commitRefs, sortedRefs(refs))
	f.mu.Unlock()

	if err := f.enter(ctx, "Commits"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[forge.ChangeRef]forge.CommitsResult, len(refs))
	for _, ref := range refs {
		if err := f.failRepo[ref.Repo]; err != nil {
			out[ref] = forge.CommitsResult{Err: err}
			continue
		}
		out[ref] = forge.CommitsResult{Commits: slices.Clone(f.commits[ref])}
	}
	return out, nil
}

func (f *Fake) Viewer(ctx context.Context) (string, error) {
	if err := f.enter(ctx, "Viewer"); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.viewer, nil
}

func (f *Fake) ByBranch(ctx context.Context, r forge.RepoRef, branch string) ([]forge.Change, error) {
	if err := f.enter(ctx, "ByBranch"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return nil, err
	}
	var out []forge.Change
	for _, c := range f.changes[r] {
		if c.Head.Ref == branch {
			out = append(out, light(c))
		}
	}
	slices.SortFunc(out, func(a, b forge.Change) int { return b.Number - a.Number })
	return out, nil
}

func (f *Fake) Search(ctx context.Context, query string, _ int) ([]forge.Change, error) {
	if err := f.enter(ctx, "Search"); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []forge.Change
	for _, c := range f.search[query] {
		out = append(out, light(c))
	}
	return out, nil
}

func (f *Fake) Probe(ctx context.Context, r forge.RepoRef) (forge.ProbeResult, error) {
	if err := f.enter(ctx, "Probe"); err != nil {
		return forge.ProbeResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.ProbeResult{}, err
	}
	return forge.ProbeResult{Changed: f.probe[r]}, nil
}

func (f *Fake) RefChecks(ctx context.Context, r forge.RepoRef, ref string) (forge.RefChecks, error) {
	if err := f.enter(ctx, "RefChecks"); err != nil {
		return forge.RefChecks{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.RefChecks{}, err
	}
	rc, ok := f.refChecks[r][ref]
	if !ok {
		return forge.RefChecks{}, forge.ErrNotFound
	}
	return copyRefChecks(rc), nil
}

func (f *Fake) Runs(ctx context.Context, r forge.RepoRef, branch string) (forge.RunList, error) {
	if err := f.enter(ctx, "Runs"); err != nil {
		return forge.RunList{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.RunList{}, err
	}
	var out forge.RunList
	for _, run := range f.runs[r] {
		if branch != "" && run.Branch != branch {
			continue
		}
		if len(out.Runs) == maxRuns {
			out.Truncated = true
			break
		}
		out.Runs = append(out.Runs, run)
	}
	return out, nil
}

func (f *Fake) Run(ctx context.Context, r forge.RepoRef, id int64) (forge.Run, error) {
	if err := f.enter(ctx, "Run"); err != nil {
		return forge.Run{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.Run{}, err
	}
	if run, ok := f.runOverride[r][id]; ok {
		return run, nil
	}
	for _, run := range f.runs[r] {
		if run.ID == id {
			return run, nil
		}
	}
	return forge.Run{}, forge.ErrNotFound
}

func (f *Fake) Job(ctx context.Context, r forge.RepoRef, id int64) (forge.Job, error) {
	if err := f.enter(ctx, "Job"); err != nil {
		return forge.Job{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failRepo[r]; err != nil {
		return forge.Job{}, err
	}
	job, ok := f.jobs[r][id]
	if !ok {
		return forge.Job{}, forge.ErrNotFound
	}
	return copyJob(job), nil
}

func copyRefChecks(rc forge.RefChecks) forge.RefChecks {
	rc.Checks.Runs = slices.Clone(rc.Checks.Runs)
	return rc
}

func copyJob(j forge.Job) forge.Job {
	j.Labels = slices.Clone(j.Labels)
	j.Steps = slices.Clone(j.Steps)
	return j
}

// light returns c as a fetch that did not select checks returns it.
func light(c forge.Change) forge.Change {
	c.Checks = forge.Checks{Omitted: true}
	return c
}

// lookup requires f.mu held.
func (f *Fake) lookup(r forge.RepoRef, number int) (forge.Change, bool) {
	for _, c := range f.changes[r] {
		if c.Number == number {
			return c, true
		}
	}
	return forge.Change{}, false
}

func sortedRefs(refs []forge.ChangeRef) []forge.ChangeRef {
	sorted := slices.Clone(refs)
	slices.SortFunc(sorted, func(a, b forge.ChangeRef) int {
		if c := compareRepo(a.Repo, b.Repo); c != 0 {
			return c
		}
		return a.Number - b.Number
	})
	return sorted
}

func compareRepo(a, b forge.RepoRef) int {
	switch {
	case a.String() < b.String():
		return -1
	case a.String() > b.String():
		return 1
	}
	return 0
}
