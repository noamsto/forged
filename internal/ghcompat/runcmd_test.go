package ghcompat

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

var runRepo = forge.RepoRef{Forge: "github", Host: "github.com", Owner: "noamsto", Name: "prdash"}

func sampleRuns(n int) []forge.Run {
	runs := make([]forge.Run, n)
	for i := range runs {
		runs[i] = forge.Run{
			ID: int64(1000 - i), Name: "CI", WorkflowID: 11, WorkflowPath: ".github/workflows/ci.yml",
			Event: "push", Status: "completed", Conclusion: "success", Branch: "main", Actor: "alice",
			CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		}
	}
	return runs
}

func ids(t *testing.T, stdout string) []int64 {
	t.Helper()
	var rows []struct {
		ID int64 `json:"databaseId"`
	}
	if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
		t.Fatalf("stdout %q: %v", stdout, err)
	}
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func TestRunCmdListTrimsToLimit(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(30))
	code, stdout, stderr := e.run(t, "run", "list", "-L", "3", "--json", "databaseId")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if got := ids(t, stdout); len(got) != 3 || got[0] != 1000 {
		t.Errorf("ids = %v, want 3 starting at 1000", got)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestRunCmdListWorkflowPostFilterAsksWithoutLimit(t *testing.T) {
	e := newRunEnv(t)
	runs := sampleRuns(30)
	for i := 25; i < 30; i++ {
		runs[i].Name, runs[i].WorkflowPath, runs[i].WorkflowID = "Lint", ".github/workflows/lint.yml", 22
	}
	e.serve(t).SetRuns(runRepo, runs)
	for _, w := range []string{"Lint", "lint.yml", "22"} {
		code, stdout, stderr := e.run(t, "run", "list", "-w", w, "-L", "10", "--json", "databaseId")
		if code != 0 {
			t.Fatalf("-w %s: exit = %d, stderr: %s", w, code, stderr)
		}
		if got := ids(t, stdout); len(got) != 5 {
			t.Errorf("-w %s: ids = %v, want the 5 Lint runs beyond the first 10", w, got)
		}
	}
}

func TestRunCmdListStatusEventUserFilters(t *testing.T) {
	e := newRunEnv(t)
	runs := sampleRuns(4)
	runs[1].Status, runs[1].Conclusion = "in_progress", ""
	runs[2].Conclusion = "failure"
	runs[3].Event, runs[3].Actor = "schedule", "bob"
	e.serve(t).SetRuns(runRepo, runs)
	cases := []struct {
		flag, val string
		want      int
	}{{"-s", "in_progress", 1}, {"-s", "failure", 1}, {"-e", "schedule", 1}, {"-u", "bob", 1}}
	for _, tc := range cases {
		code, stdout, stderr := e.run(t, "run", "list", tc.flag, tc.val, "--json", "databaseId")
		if code != 0 {
			t.Fatalf("%s %s: exit = %d, stderr: %s", tc.flag, tc.val, code, stderr)
		}
		if got := ids(t, stdout); len(got) != tc.want {
			t.Errorf("%s %s: ids = %v, want %d", tc.flag, tc.val, got, tc.want)
		}
	}
}

func TestRunCmdListTruncatedTooFewMatchesFallsBack(t *testing.T) {
	e := newRunEnv(t)
	e.extra = []string{"FORGED_NO_FALLBACK=1"}
	e.serve(t).SetRuns(runRepo, sampleRuns(101))
	code, stdout, stderr := e.run(t, "run", "list", "-w", "nope", "--json", "databaseId")
	if code != 1 || stdout != "" {
		t.Errorf("exit = %d, stdout = %q, want 1 and empty", code, stdout)
	}
	if want := "forged: result may be incomplete\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

func TestRunCmdListTruncatedEnoughMatchesServes(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(101))
	code, stdout, stderr := e.run(t, "run", "list", "-w", "CI", "-L", "5", "--json", "databaseId")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if got := ids(t, stdout); len(got) != 5 {
		t.Errorf("ids = %v, want 5", got)
	}
}

func TestRunCmdViewJobsFieldFallsBack(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(1))
	args := []string{"run", "view", "1000", "--json", "jobs"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunCmdViewServes(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(2))
	code, stdout, stderr := e.run(t, "run", "view", "999", "--json", "status,conclusion,databaseId")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want := `{"conclusion":"success","databaseId":999,"status":"completed"}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunCmdViewNotFoundFallsBack(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t)
	args := []string{"run", "view", "5", "--json", "status", "--max-age", "0"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, []string{"run", "view", "5", "--json", "status"})
}

func TestRunCmdDaemonDownFallsBack(t *testing.T) {
	e := newRunEnv(t)
	args := []string{"run", "list", "--json", "databaseId"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestRunCmdJQ(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(3))
	code, stdout, stderr := e.run(t, "run", "list", "--json", "databaseId", "-q", ".[].databaseId")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	if want := "1000\n999\n998\n"; stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestRunCmdJQRuntimeErrorWritesNothingBeforeFallback(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRuns(runRepo, sampleRuns(3))
	args := []string{"run", "list", "--json", "databaseId", "-q", ".[] | if .databaseId == 999 then error(\"boom\") else .databaseId end"}
	code, stdout, _ := e.run(t, args...)
	e.wantFallback(t, code, stdout, args)
}

func TestJobCmdViewServes(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetJob(runRepo, forge.Job{ID: 77, RunID: 5, Name: "build", RunnerName: "r1", Status: "completed", Conclusion: "success"})
	code, stdout, stderr := e.run(t, "job", "view", "77", "--json", "name,runnerName,runId")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want := `{"name":"build","runId":5,"runnerName":"r1"}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestJobCmdNotFound(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t)
	code, stdout, stderr := e.run(t, "job", "view", "77", "--json", "name")
	if code != 1 || stdout != "" || stderr != "forged: not found\n" {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestJobCmdUsageError(t *testing.T) {
	e := newRunEnv(t)
	code, _, stderr := e.run(t, "job", "view", "abc", "--json", "name")
	if code != 2 || stderr == "" {
		t.Errorf("exit = %d, stderr = %q, want 2 and a message", code, stderr)
	}
}

func TestJobCmdDaemonDownFails(t *testing.T) {
	e := newRunEnv(t)
	code, _, stderr := e.run(t, "job", "view", "77", "--json", "name")
	if code != 1 || stderr == "" {
		t.Errorf("exit = %d, stderr = %q, want 1 and a message", code, stderr)
	}
	if _, called := e.stubArgv(t); called {
		t.Error("stub gh was called")
	}
}

func TestChecksCmdRollupAndSHA(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRefChecks(runRepo, "refs/heads/main", forge.RefChecks{Ref: "refs/heads/main", SHA: "abc123", Checks: forge.Checks{Rollup: forge.RollupPass}})
	code, stdout, stderr := e.run(t, "checks", "refs/heads/main", "--json", "rollup,sha")
	if code != 0 {
		t.Fatalf("exit = %d, stderr: %s", code, stderr)
	}
	want := `{"rollup":"pass","sha":"abc123"}` + "\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestChecksCmdRejectsEmptyQualifiedRef(t *testing.T) {
	e := newRunEnv(t)
	for _, ref := range []string{"refs/heads/", "refs/tags/"} {
		if code, _, stderr := e.run(t, "checks", ref, "--json", "sha"); code != 2 {
			t.Errorf("checks %s: exit = %d, want 2; stderr: %s", ref, code, stderr)
		}
	}
}

func TestChecksCmdJQ(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRefChecks(runRepo, "main", forge.RefChecks{Ref: "main", SHA: "abc123"})
	code, stdout, stderr := e.run(t, "checks", "main", "--json", "sha", "-q", ".sha")
	if code != 0 || stdout != "abc123\n" {
		t.Errorf("exit = %d, stdout = %q, stderr: %s", code, stdout, stderr)
	}
}

func TestChecksCmdTruncatedRollupFails(t *testing.T) {
	e := newRunEnv(t)
	e.serve(t).SetRefChecks(runRepo, "main", forge.RefChecks{Ref: "main", SHA: "abc", Checks: forge.Checks{Truncated: true}})
	code, stdout, stderr := e.run(t, "checks", "main", "--json", "statusCheckRollup")
	if code != 1 || stdout != "" || stderr != "forged: check rollup is truncated\n" {
		t.Errorf("exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}
}
