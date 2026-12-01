package ghcompat

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

func keysOf[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func TestRunFields(t *testing.T) {
	want := strings.Fields("attempt conclusion createdAt databaseId displayTitle event headBranch headSha name number startedAt status updatedAt url workflowDatabaseId workflowName")
	slices.Sort(want)
	if got := keysOf(runFields); !slices.Equal(got, want) {
		t.Errorf("runFields keys = %v, want %v", got, want)
	}
}

func TestJobFields(t *testing.T) {
	want := strings.Fields("completedAt conclusion databaseId name startedAt status steps url runnerName runnerGroupName runnerId runId runAttempt headSha labels")
	slices.Sort(want)
	if got := keysOf(jobFields); !slices.Equal(got, want) {
		t.Errorf("jobFields keys = %v, want %v", got, want)
	}
}

func TestChecksFields(t *testing.T) {
	want := strings.Fields("ref sha rollup truncated statusCheckRollup checkRuns")
	slices.Sort(want)
	if got := keysOf(checksFields); !slices.Equal(got, want) {
		t.Errorf("checksFields keys = %v, want %v", got, want)
	}
}

func testRun() forge.Run {
	return forge.Run{
		ID: 42, Name: "CI", WorkflowID: 7, WorkflowPath: ".github/workflows/ci.yml",
		DisplayTitle: "fix it", Event: "push", Status: "in_progress",
		Branch: "main", SHA: "abc123", Number: 9, Attempt: 2,
		URL:       "https://github.com/o/r/actions/runs/42",
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		UpdatedAt: time.Date(2026, 1, 2, 3, 5, 5, 0, time.UTC),
	}
}

func TestShapeRunGolden(t *testing.T) {
	got := ShapeRun(testRun(), slices.Sorted(maps.Keys(runFields)))
	const want = `{"attempt":2,"conclusion":"","createdAt":"2026-01-02T03:04:05Z","databaseId":42,"displayTitle":"fix it","event":"push","headBranch":"main","headSha":"abc123","name":"CI","number":9,"startedAt":"0001-01-01T00:00:00Z","status":"in_progress","updatedAt":"2026-01-02T03:05:05Z","url":"https://github.com/o/r/actions/runs/42","workflowDatabaseId":7,"workflowName":"CI"}`
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Errorf("run shape\n got: %s\nwant: %s", b, want)
	}
}

func TestShapeRunSubsetAndList(t *testing.T) {
	if got := ShapeRun(testRun(), []string{"status", "nope"}); !reflect.DeepEqual(got, map[string]any{"status": "in_progress"}) {
		t.Errorf("subset = %v", got)
	}
	got := ShapeRuns([]forge.Run{testRun(), testRun()}, []string{"databaseId"})
	if len(got) != 2 || got[1]["databaseId"] != int64(42) {
		t.Errorf("list = %v", got)
	}
	if got := ShapeRuns(nil, []string{"databaseId"}); got == nil || len(got) != 0 {
		t.Errorf("empty list = %#v, want non-nil empty", got)
	}
}

func TestShapeJob(t *testing.T) {
	j := forge.Job{
		ID: 5, RunID: 42, RunAttempt: 1, Name: "build", Status: "completed", Conclusion: "success",
		SHA: "abc123", URL: "u", RunnerID: 3, RunnerName: "r1", RunnerGroupName: "g",
		StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Steps: []forge.JobStep{{Name: "Set up job", Status: "completed", Conclusion: "success", Number: 1,
			StartedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}},
	}
	b, err := json.Marshal(ShapeJob(j, []string{"completedAt", "steps", "labels", "runnerName"}))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"completedAt":"0001-01-01T00:00:00Z","labels":[],"runnerName":"r1","steps":[{"completedAt":"0001-01-01T00:00:00Z","conclusion":"success","name":"Set up job","number":1,"startedAt":"2026-01-02T03:04:05Z","status":"completed"}]}`
	if string(b) != want {
		t.Errorf("job shape\n got: %s\nwant: %s", b, want)
	}
	b, _ = json.Marshal(ShapeJob(forge.Job{}, []string{"steps"}))
	if string(b) != `{"steps":[]}` {
		t.Errorf("empty steps = %s", b)
	}
}

func TestShapeChecksRollup(t *testing.T) {
	rc := forge.RefChecks{Ref: "main", SHA: "abc", Checks: forge.Checks{Rollup: forge.RollupPending}}
	got := ShapeChecks(rc, []string{"rollup", "sha", "ref", "truncated", "statusCheckRollup"})
	want := map[string]any{"rollup": "pending", "sha": "abc", "ref": "main", "truncated": false, "statusCheckRollup": []any{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("checks shape = %#v, want %#v", got, want)
	}
}

func TestServableChecks(t *testing.T) {
	rc := forge.RefChecks{Checks: forge.Checks{Truncated: true}}
	for field, msg := range map[string]string{
		"statusCheckRollup": "check rollup is truncated",
		"checkRuns":         "check runs are truncated",
	} {
		if err := servableChecks(rc, []string{"sha", field}); err == nil || err.Error() != msg {
			t.Errorf("%s: err = %v, want %q", field, err, msg)
		}
	}
	if err := servableChecks(rc, []string{"rollup", "sha", "truncated"}); err != nil {
		t.Errorf("scalar fields on truncated list: %v", err)
	}
	if err := servableChecks(forge.RefChecks{}, []string{"statusCheckRollup", "checkRuns"}); err != nil {
		t.Errorf("complete list: %v", err)
	}
}
