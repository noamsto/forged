package ghcompat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/cache"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
	"github.com/noamsto/forged/internal/server"
)

// TestMain turns the test binary into a helper that runs the command named by args[0], so a fallback
// syscall.Exec replaces the helper process rather than the test.
func TestMain(m *testing.M) {
	if os.Getenv("GO_WANT_HELPER") == "1" {
		i := slices.Index(os.Args, "--")
		args := os.Args[i+1:]
		cmd := Run
		switch args[0] {
		case "run":
			cmd = RunCmd
		case "job":
			cmd = JobCmd
		case "checks":
			cmd = ChecksCmd
		}
		os.Exit(cmd(args, os.Stdout, os.Stderr, os.Getenv))
	}
	os.Exit(m.Run())
}

const stubExit = 7

type runEnv struct {
	stubOut string
	sock    string
	extra   []string
	path    string
	dir     string
	cache   *cache.Cache
}

func newRunEnv(t *testing.T) *runEnv {
	t.Helper()
	isolateGit(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STUB_OUT\"\nexit " + strconv.Itoa(stubExit) + "\n"
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sd, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sd) })
	return &runEnv{
		stubOut: filepath.Join(t.TempDir(), "stub.out"),
		sock:    filepath.Join(sd, "s.sock"),
		path:    bin + string(os.PathListSeparator) + filepath.Dir(gitPath),
		dir:     t.TempDir(),
	}
}

// run executes Run in a helper process and returns exit code, stdout, stderr.
func (e *runEnv) run(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"--"}, args...)...)
	cmd.Dir = e.dir
	cmd.Env = append([]string{
		"PATH=" + e.path,
		"GO_WANT_HELPER=1",
		"STUB_OUT=" + e.stubOut,
		"FORGED_SOCKET=" + e.sock,
		"GH_REPO=noamsto/prdash",
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
	}, e.extra...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatal(err)
		}
		code = ee.ExitCode()
	}
	return code, stdout.String(), stderr.String()
}

func (e *runEnv) stubArgv(t *testing.T) ([]string, bool) {
	t.Helper()
	b, err := os.ReadFile(e.stubOut)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"), true
}

func (e *runEnv) serve(t *testing.T) *forgetest.Fake {
	t.Helper()
	fake := forgetest.New()
	e.serveWith(t, fake)
	return fake
}

// serveWith runs the daemon over p, for the tests that skew one provider
// method, and keeps the daemon's cache reachable for the ones that read it.
func (e *runEnv) serveWith(t *testing.T, p forge.Provider) *cache.Cache {
	t.Helper()
	o := cache.DefaultOptions()
	o.Clock = clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	o.BatchWindow = 0
	c := cache.New(map[string]forge.Provider{"github/github.com": p}, o)
	e.cache = c
	ln, err := net.Listen("unix", e.sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: server.New(c, "v-test")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return c
}

func (e *runEnv) wantFallback(t *testing.T, code int, stdout string, args []string) {
	t.Helper()
	if code != stubExit {
		t.Errorf("exit = %d, want %d (stub's code)", code, stubExit)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	got, ok := e.stubArgv(t)
	if !ok {
		t.Fatal("stub gh was not called")
	}
	if !slices.Equal(got, args) {
		t.Errorf("stub argv = %q, want %q", got, args)
	}
}

var allFieldsArg = strings.Join(allFields, ",")

func TestRunDaemonDownFallsBack(t *testing.T) {
	e := newRunEnv(t)
	args := []string{"pr", "view", "213", "-R", "noamsto/prdash", "--json", allFieldsArg}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunUnsupportedFieldFallsBack(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t)
	args := []string{"pr", "view", "213", "-R", "noamsto/prdash", "--json", "files"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunJQCompileErrorFallsBack(t *testing.T) {
	e := newRunEnv(t)
	fake := e.serve(t)
	fake.SetChanges(refUser().Repo, []forge.Change{refUser()})
	args := []string{"pr", "view", "213", "-R", "noamsto/prdash", "--json", "number", "--jq", ".["}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunDaemonNotFoundFallsBack(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t) // fake knows no changes: 404
	args := []string{"pr", "view", "999", "-R", "noamsto/prdash", "--json", "number"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunServesViewFromDaemon(t *testing.T) {
	e := newRunEnv(t)
	c := refUser()
	e.serve(t).SetChanges(c.Repo, []forge.Change{c})

	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", allFieldsArg)
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "view_all_fields.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if stdout != string(want) {
		t.Errorf("stdout:\n%s\nwant:\n%s", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestRunServesViewWithJQ(t *testing.T) {
	e := newRunEnv(t)
	c := refUser()
	e.serve(t).SetChanges(c.Repo, []forge.Change{c})

	code, stdout, stderr := e.run(t, "pr", "view", "213", "--json", "title", "-q", ".title", "--max-age", "0")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if want := c.Title + "\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

// branchPR is refUser as a change whose head is head, for the branch-name
// target tests.
func branchPR(number int, state forge.State, head string) forge.Change {
	c := refUser()
	c.Number, c.State, c.Head.Ref = number, state, head
	return c
}

func TestRunServesViewByBranchName(t *testing.T) {
	e := newRunEnv(t)
	c := branchPR(213, forge.StateOpen, "feat/x")
	e.serve(t).SetChanges(c.Repo, []forge.Change{c})

	code, stdout, stderr := e.run(t, "pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number,headRefName")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if want := `{"headRefName":"feat/x","number":213}` + "\n"; stdout != want {
		t.Errorf("stdout = %s, want %s", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

// TestRunViewBranchWithoutChangeExitsLikeGh pins gh's own wording and exit
// code: gh answers an unmatched branch target itself, so forged never falls
// back to it — not even with FORGED_NO_FALLBACK, which would only swap the
// message for forged's own.
func TestRunViewBranchWithoutChangeExitsLikeGh(t *testing.T) {
	for _, noFallback := range []bool{false, true} {
		name, extra := "fallback allowed", []string(nil)
		if noFallback {
			name, extra = "FORGED_NO_FALLBACK", []string{"FORGED_NO_FALLBACK=1"}
		}
		t.Run(name, func(t *testing.T) {
			e := newRunEnv(t)
			e.extra = extra
			c := branchPR(213, forge.StateOpen, "feat/x")
			e.serve(t).SetChanges(c.Repo, []forge.Change{c})

			code, stdout, stderr := e.run(t, "pr", "view", "nope", "-R", "noamsto/prdash", "--json", "number")
			if code != 1 {
				t.Errorf("exit = %d, want 1", code)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if want := "no pull requests found for branch \"nope\"\n"; stderr != want {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
			if _, called := e.stubArgv(t); called {
				t.Error("stub gh was called")
			}
		})
	}
}

// TestRunViewBranchNameServesMostRecentOpen: gh takes the newest PR on the
// branch, and the higher-numbered closed one must not win the lookup.
func TestRunViewBranchNameServesMostRecentOpen(t *testing.T) {
	e := newRunEnv(t)
	c := branchPR(100, forge.StateOpen, "feat/x")
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{
		c,
		branchPR(101, forge.StateOpen, "feat/x"),
		branchPR(102, forge.StateClosed, "feat/x"),
	})

	code, stdout, stderr := e.run(t, "pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number,state")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if want := `{"number":101,"state":"OPEN"}` + "\n"; stdout != want {
		t.Errorf("stdout = %s, want %s", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

// TestRunViewBranchServesAPROpenedAfterTheCachedList: a cached list is only
// as young as its fetch, so "nothing open here" is not yet an answer. Forged
// reads once more with a forced fresh fetch, and gh's no-match words are
// reserved for a branch a fresh read came back empty on.
func TestRunViewBranchServesAPROpenedAfterTheCachedList(t *testing.T) {
	e := newRunEnv(t)
	closed := branchPR(213, forge.StateClosed, "feat/x")
	fake := e.serve(t)
	fake.SetChanges(closed.Repo, []forge.Change{closed})

	// Prime the daemon's by-branch cache while the branch has nothing open.
	if _, err := e.cache.Read(context.Background(), forge.ByBranch(closed.Repo, "feat/x"), cache.ReadOpts{}); err != nil {
		t.Fatal(err)
	}
	if n := fake.Calls("ByBranch"); n != 1 {
		t.Fatalf("ByBranch calls = %d, want the one priming read", n)
	}
	fake.SetChanges(closed.Repo, []forge.Change{closed, branchPR(214, forge.StateOpen, "feat/x")})

	code, stdout, stderr := e.run(t, "pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number,state")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if want := `{"number":214,"state":"OPEN"}` + "\n"; stdout != want {
		t.Errorf("stdout = %s, want %s", stdout, want)
	}
	// Two by-branch reads, one provider call between them: the first answer came
	// from the cache, which is what made the second one necessary.
	if n := fake.Calls("ByBranch"); n != 2 {
		t.Errorf("ByBranch calls = %d, want 2: the cached read, then one forced fresh", n)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

// TestRunViewBranchOnlyClosedFallsBack: gh serves the newest PR on a branch in
// any state, so a branch whose PRs are all closed or merged is not "not found":
// forged hands gh the question rather than answer it wrongly.
func TestRunViewBranchOnlyClosedFallsBack(t *testing.T) {
	e := newRunEnv(t)
	merged := branchPR(213, forge.StateMerged, "feat/x")
	e.serve(t).SetChanges(merged.Repo, []forge.Change{merged})

	args := []string{"pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number,state"}
	code, stdout, stderr := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
	if strings.Contains(stderr, "no pull requests found") {
		t.Errorf("stderr = %q, want no no-match answer for a branch with a merged PR", stderr)
	}
}

// TestRunViewBranchFullListFallsBack: a by-branch list at the provider's cap
// says "these 100", not "these are all", so it cannot prove the branch has no
// open PR. Forged hands gh the question instead of answering it.
func TestRunViewBranchFullListFallsBack(t *testing.T) {
	// internal/github/lists.go byBranchSize: the provider's own bound on a
	// by-branch list, pinned here rather than read from ghcompat's copy.
	const fullByBranchList = 100
	e := newRunEnv(t)
	cs := make([]forge.Change, 0, fullByBranchList)
	for n := range fullByBranchList {
		cs = append(cs, branchPR(n+1, forge.StateClosed, "feat/x"))
	}
	fake := e.serve(t)
	fake.SetChanges(cs[0].Repo, cs)

	args := []string{"pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number"}
	code, stdout, stderr := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
	if strings.Contains(stderr, "no pull requests found") {
		t.Errorf("stderr = %q, want no no-match answer from a list that cannot prove one", stderr)
	}
	if n := fake.Calls("ByBranch"); n < 2 {
		t.Errorf("ByBranch calls = %d, want the first read and the forced fresh one", n)
	}
}

// offBranchByBranch answers a by-branch read with one more change than the
// branch asked for, the way a daemon whose list is stale or keyed wrong does.
// Nothing it reports about the branch is trustworthy, so forged neither serves
// it nor answers from it.
type offBranchByBranch struct {
	*forgetest.Fake
	off forge.Change
}

func (f offBranchByBranch) ByBranch(ctx context.Context, r forge.RepoRef, branch string) ([]forge.Change, error) {
	cs, err := f.Fake.ByBranch(ctx, r, branch)
	if err != nil {
		return nil, err
	}
	return append(cs, f.off), nil
}

func TestRunViewBranchOffBranchAnswerFallsBack(t *testing.T) {
	e := newRunEnv(t)
	c := branchPR(213, forge.StateOpen, "feat/x")
	foreign := branchPR(214, forge.StateOpen, "feat/other")
	fake := forgetest.New()
	fake.SetChanges(c.Repo, []forge.Change{c, foreign})
	e.serveWith(t, offBranchByBranch{Fake: fake, off: foreign})

	args := []string{"pr", "view", "feat/x", "-R", "noamsto/prdash", "--json", "number"}
	code, stdout, stderr := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
	if strings.Contains(stderr, "no pull requests found") {
		t.Errorf("stderr = %q, want no no-match answer from an untrustworthy list", stderr)
	}
}

func TestRunNoFallbackDaemonDownFails(t *testing.T) {
	e := newRunEnv(t)
	e.extra = []string{"FORGED_NO_FALLBACK=1"}
	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", allFieldsArg)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty", stdout)
	}
	if strings.TrimSpace(stderr) == "" {
		t.Error("no error on stderr")
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestRunFallbackStripsMaxAge(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
	}{
		{
			"separate value",
			[]string{"pr", "view", "213", "--max-age", "0", "--json", "number"},
			[]string{"pr", "view", "213", "--json", "number"},
		},
		{
			"equals value",
			[]string{"pr", "view", "213", "--max-age=0", "--json", "number"},
			[]string{"pr", "view", "213", "--json", "number"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRunEnv(t)
			code, stdout, _ := e.run(t, tc.args...)
			e.wantFallback(t, code, stdout, tc.want)
		})
	}
}

func TestRunJQRuntimeErrorWritesNothingBeforeFallback(t *testing.T) {
	e := newRunEnv(t)
	c := refUser()
	e.serve(t).SetChanges(c.Repo, []forge.Change{c})
	args := []string{"pr", "view", "213", "--json", "number", "--jq", `.number, error("x")`}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

// oldDaemonChange is how a change cached before createdAt and closingIssues
// existed looks on the wire: neither key is present.
func oldDaemonChange() forge.Change { return refUser() }

func TestRunStaleDaemonGhFieldFallsBack(t *testing.T) {
	for _, field := range []string{"closingIssuesReferences", "createdAt", "latestReviews", "baseRefOid", "mergeCommit"} {
		t.Run(field, func(t *testing.T) {
			e := newRunEnv(t)
			c := oldDaemonChange()
			e.serve(t).SetChanges(c.Repo, []forge.Change{c})
			args := []string{"pr", "view", "213", "-R", "noamsto/prdash", "--json", field}
			code, stdout, _ := e.run(t, args...)
			e.wantFallback(t, code, stdout, args)
		})
	}
}

func TestRunStaleDaemonServesOldFields(t *testing.T) {
	e := newRunEnv(t)
	c := oldDaemonChange()
	e.serve(t).SetChanges(c.Repo, []forge.Change{c})
	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "number,statusCheckRollup")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if !strings.HasPrefix(stdout, `{"number":213,"statusCheckRollup":[`) {
		t.Errorf("stdout = %s", stdout)
	}
}

func TestRunForgedOnlyFieldNeedsFreshData(t *testing.T) {
	for _, field := range []string{"checkRuns", "reviewThreads"} {
		t.Run(field, func(t *testing.T) {
			e := newRunEnv(t)
			c := oldDaemonChange()
			e.serve(t).SetChanges(c.Repo, []forge.Change{c})
			code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", field)
			if code == 0 {
				t.Error("exit = 0, want non-zero")
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want empty", stdout)
			}
			if !strings.Contains(stderr, "forged: ") || !strings.Contains(stderr, field+" is a forged extension") {
				t.Errorf("stderr = %q, want a forged error naming %s", stderr, field)
			}
		})
	}
}

func TestRunForgedOnlyFieldDaemonDownExplains(t *testing.T) {
	e := newRunEnv(t)
	code, _, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "checkRuns")
	if code == 0 {
		t.Error("exit = 0, want non-zero")
	}
	if !strings.Contains(stderr, "checkRuns is a forged extension") {
		t.Errorf("stderr = %q", stderr)
	}
}

func TestRunForgedOnlyFieldNoFallbackPrintsOnce(t *testing.T) {
	e := newRunEnv(t)
	e.extra = []string{"FORGED_NO_FALLBACK=1"}
	code, _, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "checkRuns")
	if code != 1 || strings.Count(stderr, "forged:") != 1 {
		t.Errorf("exit = %d, stderr = %q", code, stderr)
	}
}

func TestRunServesReviewThreadsRollupAndClosingIssues(t *testing.T) {
	e := newRunEnv(t)
	c := threadedChange()
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{c})
	setConversation(t, fake, c)

	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "reviewThreads,statusCheckRollup,closingIssuesReferences")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	const want = `{
	  "closingIssuesReferences": [{"id": "I_1", "number": 212, "url": "https://github.com/noamsto/prdash/issues/212",
	    "repository": {"id": "R_1", "name": "prdash", "owner": {"id": "U_1", "login": "noamsto"}}}],
	  "reviewThreads": [
	    {"id": "PRRT_1", "isResolved": true, "isOutdated": true, "path": "main.go", "line": null, "startLine": null,
	     "resolvedBy": {"login": "ada"}, "commentsTruncated": false,
	     "comments": [{"id": "PRRC_1", "author": {"login": "copilot-pull-request-reviewer"}, "authorAssociation": "CONTRIBUTOR",
	       "body": "nit", "createdAt": "2026-11-21T10:00:00Z", "url": "https://github.com/noamsto/prdash/pull/213#discussion_r1"}]},
	    {"id": "PRRT_2", "isResolved": false, "isOutdated": false, "path": "a/b.go", "line": 12, "startLine": 10,
	     "resolvedBy": null, "commentsTruncated": true, "comments": []}],
	  "statusCheckRollup": [
	    {"__typename": "CheckRun", "name": "gate", "workflowName": "CI", "status": "COMPLETED", "conclusion": "SUCCESS",
	     "startedAt": "2026-11-23T14:44:49Z", "completedAt": "2026-11-23T14:47:27Z",
	     "detailsUrl": "https://github.com/noamsto/prdash/actions/runs/45197482936/job/137771730030"},
	    {"__typename": "StatusContext", "context": "ci/legacy", "state": "FAILURE", "targetUrl": "https://ci.example/1", "startedAt": "0001-01-01T00:00:00Z"},
	    {"__typename": "CheckRun", "name": "lint", "workflowName": "Lint", "status": "IN_PROGRESS", "conclusion": "",
	     "startedAt": "0001-01-01T00:00:00Z", "completedAt": "0001-01-01T00:00:00Z",
	     "detailsUrl": "https://github.com/noamsto/prdash/actions/runs/45197482937/job/137771730031"}]
	}`
	var wantV any
	if err := json.Unmarshal([]byte(want), &wantV); err != nil {
		t.Fatal(err)
	}
	compareJSON(t, "$", got, wantV)
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestRunServesCommentsAndReviews(t *testing.T) {
	e := newRunEnv(t)
	c := threadedChange()
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{c})
	setConversation(t, fake, c)

	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "comments,reviews", "-q", `.comments[0].body + " " + .reviews[0].state`)
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if stdout != "merged COMMENTED\n" {
		t.Errorf("stdout = %q", stdout)
	}
}

// TestRunServesViewCommits: --json commits is answered from the daemon, in gh's
// own shape (testdata/view_commits.golden, captured from gh's output for the
// same PR) — the served commits can only come from the include=commits fetch,
// since the change the daemon caches holds none.
func TestRunServesViewCommits(t *testing.T) {
	e := newRunEnv(t)
	c := committedChange()
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{setCommits(t, fake, c)})

	code, stdout, stderr := e.run(t, "pr", "view", "213", "-R", "noamsto/prdash", "--json", "commits")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "view_commits.golden"))
	if err != nil {
		t.Fatal(err)
	}
	if stdout != string(want) {
		t.Errorf("stdout:\n%s\nwant:\n%s", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestRunListAuthor(t *testing.T) {
	repo := refUser().Repo
	mk := func(n int, login string) forge.Change {
		c := threadedChange()
		c.Number, c.State = n, forge.StateOpen
		c.Author = forge.Actor{Login: login}
		c.Conversation = nil
		return c
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"login", []string{"-A", "ALICE"}, "5 3\n"},
		{"me", []string{"--author", "@me"}, "4\n"},
		{"limit", []string{"--author=alice", "-L", "1"}, "5\n"},
		{"limit above daemon cap", []string{"--author=alice", "-L", "200"}, "5 3\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRunEnv(t)
			fake := e.serve(t)
			fake.SetViewer("bob")
			fake.SetChanges(repo, []forge.Change{mk(3, "alice"), mk(4, "bob"), mk(5, "alice")})
			args := append([]string{"pr", "list", "-R", "noamsto/prdash", "--json", "number", "-q", `[.[].number] | join(" ")`}, tc.args...)
			code, stdout, stderr := e.run(t, args...)
			if code != 0 {
				t.Fatalf("exit = %d, stderr: %s", code, stderr)
			}
			if stdout != tc.want {
				t.Errorf("stdout = %q, want %q", stdout, tc.want)
			}
		})
	}
}

func TestRunListConversationFields(t *testing.T) {
	e := newRunEnv(t)
	c := threadedChange()
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{c})
	setConversation(t, fake, c)

	code, stdout, stderr := e.run(t, "pr", "list", "-R", "noamsto/prdash", "-s", "all", "-H", c.Head.Ref, "--json", "number,comments", "-q", ".[0].comments[0].id")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if stdout != "IC_1\n" {
		t.Errorf("stdout = %q", stdout)
	}
}

// TestRunListCommits: `gh pr list --json commits` is served too, each change
// carrying its own commits in gh's order (oldest first).
func TestRunListCommits(t *testing.T) {
	e := newRunEnv(t)
	c := committedChange()
	fake := e.serve(t)
	fake.SetChanges(c.Repo, []forge.Change{setCommits(t, fake, c)})

	code, stdout, stderr := e.run(t, "pr", "list", "-R", "noamsto/prdash", "-s", "all", "-H", c.Head.Ref,
		"--json", "number,commits", "-q", `[.[0].commits[].oid] | join(",")`)
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want := "29013b709fc074e90edbca22f58c82fafe10f73c,ab3efc24f8e74f7588f06d0d368d31279166950d\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func setConversation(t *testing.T, fake *forgetest.Fake, c forge.Change) {
	t.Helper()
	if c.Conversation == nil {
		t.Fatal("change has no conversation")
	}
	fake.SetConversation(forge.ChangeRef{Repo: c.Repo, Number: c.Number}, *c.Conversation)
}

// setCommits scripts c's commits on the provider and returns c without them:
// a cached change never holds commits, so what the daemon serves can only be
// the include=commits fetch.
func setCommits(t *testing.T, fake *forgetest.Fake, c forge.Change) forge.Change {
	t.Helper()
	if c.Commits == nil {
		t.Fatal("change has no commits")
	}
	fake.SetCommits(forge.ChangeRef{Repo: c.Repo, Number: c.Number}, c.Commits)
	c.Commits = nil
	return c
}

func TestReadOptionsChecksForRollupFields(t *testing.T) {
	for _, tc := range []struct {
		fields []string
		want   bool
	}{
		{[]string{"number", "statusCheckRollup"}, true},
		{[]string{"checkRuns"}, true},
		{[]string{"number", "title"}, false},
	} {
		o, err := readOptions(Request{Fields: tc.fields}, func(string) string { return "" })
		if err != nil || o.Checks != tc.want {
			t.Errorf("readOptions(%v).Checks = %v, %v; want %v", tc.fields, o.Checks, err, tc.want)
		}
	}
}

func TestServableRefusesOmittedChecks(t *testing.T) {
	c := forge.Change{CreatedAt: time.Now(), Checks: forge.Checks{Omitted: true}}
	for _, f := range []string{"statusCheckRollup", "checkRuns"} {
		if err := servable(c, []string{f}); err == nil || err.Error() != "checks were not fetched" {
			t.Errorf("servable(%s) = %v", f, err)
		}
	}
	if err := servable(c, []string{"title"}); err != nil {
		t.Errorf("servable(title) = %v", err)
	}
}

// TestServableRefusesUnfetchedCommits is the old-daemon oracle: a daemon that
// never fills Commits must not be served an empty array as if the PR had none.
func TestServableRefusesUnfetchedCommits(t *testing.T) {
	c := forge.Change{CreatedAt: time.Now()}
	if err := servable(c, []string{"commits"}); err == nil || err.Error() != "commits were not fetched" {
		t.Errorf("servable(commits) = %v, want \"commits were not fetched\"", err)
	}
	c.Commits = []forge.Commit{}
	if err := servable(c, []string{"commits"}); err != nil {
		t.Errorf("servable(commits) with commits = %v", err)
	}
	if err := servable(c, []string{"title"}); err != nil {
		t.Errorf("servable(title) = %v", err)
	}
}
