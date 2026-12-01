package forge_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

func TestParseRepo(t *testing.T) {
	tests := []struct {
		in   string
		want forge.RepoRef
	}{
		{"o/r", forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}},
		{"github.com/o/r", forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}},
		{"ghe.corp/o/r", forge.RepoRef{Forge: "github", Host: "ghe.corp", Owner: "o", Name: "r"}},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, err := forge.ParseRepo(tt.in)
			if err != nil {
				t.Fatalf("ParseRepo(%q) error: %v", tt.in, err)
			}
			if got != tt.want {
				t.Fatalf("ParseRepo(%q) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

func TestParseRepoRejects(t *testing.T) {
	for _, in := range []string{"", "o", "a/b/c/d", "o/"} {
		t.Run(in, func(t *testing.T) {
			if got, err := forge.ParseRepo(in); err == nil {
				t.Fatalf("ParseRepo(%q) = %+v, want error", in, got)
			}
		})
	}
}

func TestRepoRefString(t *testing.T) {
	r, err := forge.ParseRepo("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.String(), "github.com/o/r"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

func TestKeyString(t *testing.T) {
	r, err := forge.ParseRepo("o/r")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		key  forge.Key
		want string
		list bool
	}{
		{"repo-open", forge.RepoOpen(r), "repo-open:github.com/o/r", true},
		{"change", forge.ChangeKey(r, 5), "change:github.com/o/r#5", false},
		{"change-by-branch", forge.ByBranch(r, "feat/x"), "change-by-branch:github.com/o/r@feat/x", true},
		{"query", forge.Query("github", "is:open author:@me", 30), "query:github:is:open author:@me#30", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.key.String(); got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
			if got := tt.key.IsList(); got != tt.list {
				t.Fatalf("IsList() = %v, want %v", got, tt.list)
			}
		})
	}
}

func TestKeyComparable(t *testing.T) {
	r, err := forge.ParseRepo("o/r")
	if err != nil {
		t.Fatal(err)
	}
	m := map[forge.Key]int{forge.ChangeKey(r, 5): 1}
	if m[forge.ChangeKey(r, 5)] != 1 || m[forge.ChangeKey(r, 6)] != 0 {
		t.Fatal("Key does not behave as a map key")
	}
	if forge.Query("github", "q", 30) == forge.Query("github", "q", 50) {
		t.Fatal("limit must be part of the query key")
	}
}

func sampleChange(t *testing.T) forge.Change {
	t.Helper()
	r, err := forge.ParseRepo("o/r")
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	c := forge.Change{
		Repo:           r,
		Number:         5,
		URL:            "https://github.com/o/r/pull/5",
		Title:          "Add thing",
		Author:         forge.Actor{Login: "octo", Name: "Octo Cat", ID: "U_1", IsBot: true},
		State:          forge.State("open"),
		Draft:          true,
		Mergeable:      forge.Mergeable("conflict"),
		MergeState:     "dirty",
		ReviewDecision: forge.ReviewDecision("changes_requested"),
		Checks: forge.Checks{
			Rollup:    forge.Rollup("fail"),
			Truncated: true,
			Runs: []forge.CheckRun{{
				Kind:        "check",
				Name:        "build",
				Workflow:    "ci",
				URL:         "https://example.test/run/1",
				Status:      "completed",
				Conclusion:  "failure",
				StartedAt:   at,
				CompletedAt: at.Add(time.Minute),
			}},
		},
		UpdatedAt: at,
	}
	c.Head.Ref, c.Head.SHA = "feat/x", "abc123"
	c.Base.Ref = "main"
	return c
}

func TestChangeJSONRoundTrip(t *testing.T) {
	want := sampleChange(t)
	headline := "headline"
	want.AutoMerge = &forge.AutoMerge{
		Method:         "squash",
		EnabledAt:      want.UpdatedAt,
		EnabledBy:      forge.Actor{Login: "octo"},
		CommitHeadline: &headline,
	}

	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got forge.Change
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestChangeJSONShape(t *testing.T) {
	b, err := json.Marshal(sampleChange(t))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["autoMerge"]; ok {
		t.Fatalf("autoMerge must be omitted when nil: %s", b)
	}
	if _, ok := m["stack"]; ok {
		t.Fatalf("stack must be omitted when nil: %s", b)
	}
	for k, want := range map[string]any{
		"state":          "open",
		"mergeable":      "conflict",
		"mergeState":     "dirty",
		"reviewDecision": "changes_requested",
		"updatedAt":      "2026-01-02T03:04:05Z",
		"number":         float64(5),
		"draft":          true,
	} {
		if m[k] != want {
			t.Errorf("%s = %v, want %v", k, m[k], want)
		}
	}
	head, _ := m["head"].(map[string]any)
	if head["ref"] != "feat/x" || head["sha"] != "abc123" {
		t.Errorf("head = %v", m["head"])
	}
	base, _ := m["base"].(map[string]any)
	if base["ref"] != "main" {
		t.Errorf("base = %v", m["base"])
	}
	checks, _ := m["checks"].(map[string]any)
	if checks["rollup"] != "fail" || checks["truncated"] != true {
		t.Errorf("checks = %v", m["checks"])
	}
	runs, _ := checks["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("runs = %v", checks["runs"])
	}
	if s, _ := runs[0].(map[string]any)["startedAt"].(string); !strings.HasSuffix(s, "Z") {
		t.Errorf("run startedAt not RFC3339: %v", runs[0])
	}
}

func TestParseJobURL(t *testing.T) {
	tests := []struct {
		name         string
		in           string
		runID, jobID int64
	}{
		{"actions job", "https://github.com/o/r/actions/runs/123/job/456", 123, 456},
		{"trailing slash", "https://github.com/o/r/actions/runs/123/job/456/", 123, 456},
		{"query string", "https://github.com/o/r/actions/runs/123/job/456?pr=7", 123, 456},
		{"enterprise host", "https://ghe.corp/o/r/actions/runs/9/job/8", 9, 8},
		{"run without job", "https://github.com/o/r/actions/runs/123", 0, 0},
		{"check run page", "https://github.com/o/r/runs/456", 0, 0},
		{"non-numeric ids", "https://github.com/o/r/actions/runs/abc/job/def", 0, 0},
		{"non-actions url", "https://lint.example.com/runs/7", 0, 0},
		{"empty", "", 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runID, jobID := forge.ParseJobURL(tt.in)
			if runID != tt.runID || jobID != tt.jobID {
				t.Fatalf("ParseJobURL(%q) = %d, %d; want %d, %d", tt.in, runID, jobID, tt.runID, tt.jobID)
			}
		})
	}
}

func TestChangeJSONToleratesMissingNewKeys(t *testing.T) {
	old := `{"number":5,"title":"t","state":"open","reviews":[{"author":{"login":"a"},"state":"approved","submittedAt":"2026-01-02T03:04:05Z"}],` +
		`"checks":{"rollup":"pass","runs":[{"kind":"check","name":"build"}],"truncated":false}}`
	var got forge.Change
	if err := json.Unmarshal([]byte(old), &got); err != nil {
		t.Fatal(err)
	}
	if !got.CreatedAt.IsZero() || got.Base.SHA != "" || got.MergeCommit != "" || got.ClosingIssues != nil ||
		got.ClosingIssuesTruncated || got.ReviewsTruncated || got.Conversation != nil || got.Stack != nil {
		t.Fatalf("new change fields not zero: %+v", got)
	}
	if r := got.Reviews[0]; r.ID != "" || r.Body != "" || r.AuthorAssociation != "" || r.CommitOID != "" {
		t.Fatalf("new review fields not zero: %+v", r)
	}
	if r := got.Checks.Runs[0]; r.ID != 0 || r.RunID != 0 || r.RunURL != "" || r.JobID != 0 {
		t.Fatalf("new check run fields not zero: %+v", r)
	}
}

func TestChangeJSONIgnoresUnknownKeys(t *testing.T) {
	in := `{"number":5,"futureField":{"x":1},"checks":{"rollup":"pass","runs":[{"name":"b","futureRunField":1}]},` +
		`"conversation":{"reviewThreads":[{"id":"T","futureThreadField":true,"comments":[{"id":"C","futureCommentField":2}]}],"futureConvField":[]}}`
	var got forge.Change
	if err := json.Unmarshal([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	if got.Number != 5 || got.Checks.Runs[0].Name != "b" || got.Conversation.ReviewThreads[0].Comments[0].ID != "C" {
		t.Fatalf("decoded = %+v", got)
	}
}

func TestChangeJSONRoundTripNewFields(t *testing.T) {
	want := sampleChange(t)
	at := want.UpdatedAt
	want.CreatedAt = at.Add(-time.Hour)
	want.Base.SHA = "base123"
	want.MergeCommit = "merge456"
	want.ReviewsTruncated = true
	want.ClosingIssues = []forge.IssueRef{{
		ID: "I_1", Number: 9, URL: "https://github.com/o/r/issues/9", Title: "bug", State: forge.StateOpen,
		Repo: forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}, RepoID: "R_1", OwnerID: "O_1",
	}}
	want.ClosingIssuesTruncated = true
	want.Stack = &forge.Stack{Number: 3, Size: 4, BaseRef: "main", Position: 2}
	want.Checks.Runs[0].ID, want.Checks.Runs[0].RunID, want.Checks.Runs[0].JobID = 1, 2, 3
	want.Checks.Runs[0].RunURL = "https://github.com/o/r/actions/runs/2"
	want.Reviews = []forge.Review{{ID: "RV_1", Author: forge.Actor{Login: "g"}, State: "approved", Body: "ok", SubmittedAt: at, AuthorAssociation: "MEMBER", CommitOID: "abc123"}}
	want.Conversation = &forge.Conversation{
		ReviewThreads: []forge.ReviewThread{{
			ID: "T_1", Resolved: true, Outdated: true, ResolvedBy: &forge.Actor{Login: "g"}, Path: "a.go", Line: 4, StartLine: 2,
			Comments:          []forge.Comment{{ID: "C_1", Author: forge.Actor{Login: "g"}, Body: "nit", URL: "u", CreatedAt: at, UpdatedAt: at, AuthorAssociation: "MEMBER"}},
			CommentsTruncated: true,
		}},
		Comments:          []forge.Comment{{ID: "C_2", Body: "hi", CreatedAt: at, UpdatedAt: at}},
		Reviews:           want.Reviews,
		ThreadsTruncated:  true,
		CommentsTruncated: true,
		ReviewsTruncated:  true,
	}

	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got forge.Change
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, want)
	}
}

func TestSelectChanges(t *testing.T) {
	cs := []forge.Change{
		{Number: 1, State: forge.StateOpen},
		{Number: 4, State: forge.StateMerged},
		{Number: 3, State: forge.StateOpen},
		{Number: 2, State: forge.StateClosed},
	}
	numbers := func(cs []forge.Change) []int {
		var out []int
		for _, c := range cs {
			out = append(out, c.Number)
		}
		return out
	}
	tests := []struct {
		name  string
		state string
		limit int
		want  []int
	}{
		{"open newest first", "open", 30, []int{3, 1}},
		{"all", "all", 30, []int{4, 3, 2, 1}},
		{"merged", "merged", 30, []int{4}},
		{"limit truncates after filter", "all", 2, []int{4, 3}},
		{"no match", "closed", 0, []int{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := numbers(forge.SelectChanges(cs, tt.state, tt.limit))
			if got == nil {
				got = []int{}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SelectChanges(%q, %d) = %v, want %v", tt.state, tt.limit, got, tt.want)
			}
		})
	}
	if cs[0].Number != 1 || cs[1].Number != 4 {
		t.Fatal("SelectChanges reordered its input")
	}
}

func TestNormalizeRef(t *testing.T) {
	tests := map[string]string{
		"refs/heads/main":  "main",
		"refs/tags/v1":     "v1",
		"main":             "main",
		"refs/pull/1/head": "refs/pull/1/head",
	}
	for in, want := range tests {
		t.Run(in, func(t *testing.T) {
			if got := forge.NormalizeRef(in); got != want {
				t.Fatalf("NormalizeRef(%q) = %q, want %q", in, got, want)
			}
		})
	}
}

func TestIsBranchName(t *testing.T) {
	tests := []struct {
		ref  string
		want bool
	}{
		{"main", true},
		{"v1.2", true},
		{strings.Repeat("a", 39), true},
		{"", false},
		{"HEAD", false},
		{strings.Repeat("a", 40), false},
		{strings.Repeat("A", 40), false},
	}
	for _, tt := range tests {
		t.Run(tt.ref, func(t *testing.T) {
			if got := forge.IsBranchName(tt.ref); got != tt.want {
				t.Fatalf("IsBranchName(%q) = %v, want %v", tt.ref, got, tt.want)
			}
		})
	}
}

func TestRunJSON(t *testing.T) {
	run := forge.Run{
		ID:         42,
		WorkflowID: 7,
		Branch:     "main",
		Attempt:    2,
		Status:     "completed",
		Conclusion: "success",
		CreatedAt:  time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}
	raw, err := json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "workflowId", "branch", "attempt"} {
		if _, ok := fields[key]; !ok {
			t.Fatalf("run JSON has no %q key: %s", key, raw)
		}
	}
	var got forge.Run
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, run) {
		t.Fatalf("round trip = %+v, want %+v", got, run)
	}
}

func TestRunIsCompleted(t *testing.T) {
	if !(forge.Run{Status: "completed"}).IsCompleted() {
		t.Fatal("completed run not reported completed")
	}
	if (forge.Run{Status: "in_progress"}).IsCompleted() {
		t.Fatal("in_progress run reported completed")
	}
}
