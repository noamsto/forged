package ghcompat

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/jsondiff"
)

var update = flag.Bool("update", false, "rewrite golden files from current output")

var allFields = []string{
	"number", "url", "title", "state", "isDraft", "headRefName", "headRefOid", "baseRefName",
	"mergeable", "mergeStateStatus", "reviewDecision", "statusCheckRollup", "autoMergeRequest",
	"updatedAt", "author",
}

func ts(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func newChange(repo, host string, number int) forge.Change {
	c := forge.Change{Repo: forge.RepoRef{Forge: "github", Host: host, Owner: "o", Name: repo}, Number: number}
	return c
}

// Equivalent of testdata/gh_reference_user.json.
func refUser() forge.Change {
	c := newChange("prdash", "github.com", 213)
	c.Repo.Owner = "noamsto"
	c.URL = "https://github.com/noamsto/prdash/pull/213"
	c.Title = "feat: launch prdash outside a repo with the all-repos board"
	c.Author = forge.Actor{Login: "noamsto", Name: "Noam Stolero", ID: "MDQ6VXNlcjE3OTMyMzI0"}
	c.State = forge.StateMerged
	c.Head.Ref = "feat/212-launch-prdash-outside-a-repo-with-the-al"
	c.Head.SHA = "d17de1aa2f343532a3d45c3d544750834aa28327"
	c.Base.Ref = "main"
	c.Mergeable = forge.MergeableUnknown
	c.MergeState = "unknown"
	c.ReviewDecision = forge.ReviewNone
	c.Checks = forge.Checks{Rollup: forge.RollupPass, Runs: []forge.CheckRun{{
		Kind: "check", Name: "gate", Workflow: "CI", Status: "completed", Conclusion: "success",
		URL:         "https://github.com/noamsto/prdash/actions/runs/45197482936/job/137771730030",
		StartedAt:   ts("2026-11-23T14:44:49Z"),
		CompletedAt: ts("2026-11-23T14:47:27Z"),
	}}}
	c.UpdatedAt = ts("2026-11-23T16:54:41Z")
	return c
}

// Equivalent of testdata/gh_reference_bot.json.
func refBot() forge.Change {
	c := newChange("cli", "github.com", 15145)
	c.Repo.Owner = "cli"
	c.URL = "https://github.com/cli/cli/pull/15145"
	c.Title = "chore(deps): Bump github.com/charmbracelet/x/ansi from 0.11.9 to 0.11.10"
	c.Author = forge.Actor{Login: "dependabot", IsBot: true}
	c.State = forge.StateMerged
	c.Head.Ref = "dependabot/go_modules/github.com/charmbracelet/x/ansi-0.11.10"
	c.Head.SHA = "b7d38765850266766f6f4662808dca6f84789afd"
	c.Base.Ref = "trunk"
	c.Mergeable = forge.MergeableUnknown
	c.MergeState = "unknown"
	c.ReviewDecision = forge.ReviewApproved
	c.Checks = forge.Checks{Rollup: forge.RollupPass, Runs: []forge.CheckRun{
		{
			Kind: "check", Name: "label-external", Workflow: "PR Triaging", Status: "completed", Conclusion: "skipped",
			URL:         "https://github.com/cli/cli/actions/runs/45190148370/job/137746127991",
			StartedAt:   ts("2026-11-23T14:03:51Z"),
			CompletedAt: ts("2026-11-23T14:03:42Z"),
		},
		{
			Kind: "check", Name: "label-external", Workflow: "PR Triaging", Status: "completed", Conclusion: "skipped",
			URL:         "https://github.com/cli/cli/actions/runs/45190148489/job/137746091417",
			StartedAt:   ts("2026-11-23T14:03:47Z"),
			CompletedAt: ts("2026-11-23T14:03:41Z"),
		},
	}}
	c.UpdatedAt = ts("2026-11-23T18:24:29Z")
	return c
}

// Equivalent of testdata/gh_reference_automerge.json.
func refAutoMerge() forge.Change {
	c := newChange("cli", "github.com", 15028)
	c.Repo.Owner = "cli"
	c.URL = "https://github.com/cli/cli/pull/15028"
	c.Title = "Bump Go to 1.27.4"
	c.Author = forge.Actor{Login: "github-actions", IsBot: true}
	c.State = forge.StateMerged
	c.Head.Ref = "bump-go-1.27.4"
	c.Head.SHA = "06e666b930ecd87e4146db42cef1addf8361dc76"
	c.Base.Ref = "trunk"
	c.Mergeable = forge.MergeableUnknown
	c.MergeState = "unknown"
	c.ReviewDecision = forge.ReviewApproved
	c.Checks = forge.Checks{Rollup: forge.RollupPass, Runs: []forge.CheckRun{
		{
			Kind: "check", Name: "CodeQL-Build (go, manual, ./.github/codeql/codeql-config.yml)", Workflow: "Code Scanning",
			Status: "completed", Conclusion: "success",
			URL:         "https://github.com/cli/cli/actions/runs/43036761514/job/130578227800",
			StartedAt:   ts("2026-11-11T14:17:01Z"),
			CompletedAt: ts("2026-11-11T14:20:04Z"),
		},
		{
			Kind: "check", Name: "lint", Workflow: "Lint", Status: "completed", Conclusion: "success",
			URL:         "https://github.com/cli/cli/actions/runs/43036761028/job/130578217153",
			StartedAt:   ts("2026-11-11T14:17:00Z"),
			CompletedAt: ts("2026-11-11T14:22:42Z"),
		},
	}}
	c.AutoMerge = &forge.AutoMerge{
		Method:         "merge",
		EnabledAt:      ts("2026-11-11T14:17:33Z"),
		EnabledBy:      forge.Actor{Login: "babakks", Name: "Babak K. Shandiz", ID: "MDQ6VXNlcjM2NzI4OTMx"},
		AuthorEmail:    new("babakks@github.com"),
		CommitHeadline: new("Merge pull request #15028 from cli/bump-go-1.27.4"),
		CommitBody:     new("Bump Go to 1.27.4"),
	}
	c.UpdatedAt = ts("2026-11-11T14:26:42Z")
	return c
}

// Open draft PR with conflicts, an in-progress CheckRun and two StatusContexts.
func statusContextChange() forge.Change {
	c := newChange("r", "github.com", 7)
	c.URL = "https://github.com/o/r/pull/7"
	c.Title = "wip: <b>html & stuff</b>"
	c.Author = forge.Actor{Login: "alice", ID: "U_1"}
	c.State = forge.StateOpen
	c.Draft = true
	c.Head.Ref = "wip/status"
	c.Head.SHA = "abc123"
	c.Base.Ref = "main"
	c.Mergeable = forge.MergeableConflict
	c.MergeState = "dirty"
	c.ReviewDecision = forge.ReviewChangesRequested
	c.Checks = forge.Checks{Rollup: forge.RollupFail, Runs: []forge.CheckRun{
		{
			Kind: "check", Name: "build", Workflow: "CI", Status: "in_progress",
			URL: "https://github.com/o/r/actions/runs/1", StartedAt: ts("2026-11-20T10:00:00Z"),
		},
		{
			Kind: "status", Name: "ci/legacy", Status: "completed", Conclusion: "failure",
			URL: "https://ci.example/1", StartedAt: ts("2026-11-20T10:01:00Z"),
		},
		{Kind: "status", Name: "deploy", Status: "pending"},
	}}
	c.UpdatedAt = ts("2026-11-20T10:05:00Z")
	return c
}

// committedChange is refUser with the commits of cli/cli#14815, the values in
// testdata/gh_reference_commits.json, oldest commit first.
func committedChange() forge.Change {
	c := refUser()
	babak := forge.CommitAuthor{
		ID: "MDQ6VXNlcjM2NzI4OTMx", Login: "babakks", Name: "Babak K. Shandiz", Email: "babakks@github.com",
	}
	copilot := forge.CommitAuthor{
		ID:    "BOT_kgDODVMyew",
		Login: "Copilot", Name: "Copilot",
		Email: "223556219+Copilot@users.noreply.github.com",
	}
	c.Commits = []forge.Commit{
		{
			OID:             "29013b709fc074e90edbca22f58c82fafe10f73c",
			MessageHeadline: "fix(gh auth status): explain expired expiring tokens with --no-refresh",
			MessageBody:     "With --no-refresh, an expiring token past its expiry fails the scope check and was reported as invalid, with a hint to run gh auth refresh. Report it as expired instead, show its expiry details, and hint at running gh auth status without --no-refresh, or gh auth login if the refresh token has also expired.\n\nFixes #14814\n\nCo-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>\nCopilot-Session: ac178b5a-5b62-49bd-9e83-4796c7ddec46",
			CommittedDate:   ts("2026-10-24T18:48:43Z"),
			AuthoredDate:    ts("2026-10-24T18:48:43Z"),
			Authors:         []forge.CommitAuthor{babak, copilot},
		},
		{
			OID:             "ab3efc24f8e74f7588f06d0d368d31279166950d",
			MessageHeadline: "fix(gh auth status): only diagnose token expiry after HTTP 401",
			MessageBody:     "Unrelated failures such as HTTP 503 or non-timeout transport errors do not\nindicate the token was rejected, so they keep the generic error output\ninstead of the expiry-specific refresh or login hint.\n\nCo-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>\nCopilot-Session: ac178b5a-5b62-49bd-9e83-4796c7ddec46",
			CommittedDate:   ts("2026-10-24T20:05:09Z"),
			AuthoredDate:    ts("2026-10-24T20:05:09Z"),
			Authors:         []forge.CommitAuthor{babak, copilot},
		},
	}
	return c
}

func checkGolden(t *testing.T, name string, v any) {
	t.Helper()
	var buf bytes.Buffer
	if err := Encode(&buf, v, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("%s mismatch\n got: %s\nwant: %s", name, buf.Bytes(), want)
	}
}

func TestGolden(t *testing.T) {
	t.Run("view_all_fields", func(t *testing.T) {
		checkGolden(t, "view_all_fields.golden", Shape(refUser(), allFields))
	})
	t.Run("list_all_fields", func(t *testing.T) {
		checkGolden(t, "list_all_fields.golden", []map[string]any{
			Shape(refBot(), allFields), Shape(refUser(), allFields),
		})
	})
	t.Run("view_status_context", func(t *testing.T) {
		checkGolden(t, "view_status_context.golden", Shape(statusContextChange(), allFields))
	})
	t.Run("view_bot_automerge", func(t *testing.T) {
		checkGolden(t, "view_bot_automerge.golden", Shape(refAutoMerge(), allFields))
	})
	t.Run("commits", func(t *testing.T) {
		checkGolden(t, "view_commits.golden", Shape(committedChange(), []string{"commits"}))
	})
}

func TestShapeSubsetOnlyRequestedKeys(t *testing.T) {
	got := Shape(refUser(), []string{"number", "state"})
	want := map[string]any{"number": 213, "state": "MERGED"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestShapeEmptyRollupIsEmptyArray(t *testing.T) {
	c := refUser()
	c.Checks = forge.Checks{Rollup: forge.RollupNone}
	got := Shape(c, []string{"statusCheckRollup"})
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"statusCheckRollup":[]}` {
		t.Errorf("got %s", b)
	}
}

func TestEncodeTTYIndents(t *testing.T) {
	var buf bytes.Buffer
	if err := Encode(&buf, map[string]any{"b": []int{1}, "a": "x<y"}, true); err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"a\": \"x<y\",\n  \"b\": [\n    1\n  ]\n}\n"
	if buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}

// normalize round-trips through JSON so Shape's Go types compare with decoded reference data.
func normalize(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func compareJSON(t *testing.T, path string, got, want any) {
	t.Helper()
	for _, m := range jsondiff.Diff(path, got, want) {
		t.Errorf("%s: %s", m.Path, m.Msg)
	}
}

func TestShapeMatchesGhReference(t *testing.T) {
	cases := map[string]forge.Change{
		"gh_reference_user.json":      refUser(),
		"gh_reference_bot.json":       refBot(),
		"gh_reference_automerge.json": refAutoMerge(),
	}
	for file, change := range cases {
		t.Run(file, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Fatal(err)
			}
			var want any
			if err := json.Unmarshal(raw, &want); err != nil {
				t.Fatal(err)
			}
			compareJSON(t, "$", normalize(t, Shape(change, allFields)), want)
		})
	}
}

func TestShapeMetadataFields(t *testing.T) {
	c := newChange("r", "github.com", 1)
	c.ID = "PR_x"
	c.Labels = []forge.Label{{Name: "bug", Color: "d73a4a"}}
	c.Assignees = []forge.Actor{{Login: "ada", Name: "Ada", ID: "U1"}}
	c.ClosedAt = ts("2024-05-01T11:00:00Z")
	c.IsCrossRepository, c.Body, c.Additions, c.Deletions, c.ChangedFiles = true, "b", 4, 2, 1

	fields := []string{"id", "labels", "assignees", "mergedAt", "closedAt", "isCrossRepository", "body", "additions", "deletions", "changedFiles"}
	got := Shape(c, fields)
	want := map[string]any{
		"id":                "PR_x",
		"labels":            []any{map[string]any{"name": "bug", "color": "d73a4a"}},
		"assignees":         []any{map[string]any{"id": "U1", "is_bot": false, "login": "ada", "name": "Ada"}},
		"mergedAt":          nil,
		"closedAt":          "2024-05-01T11:00:00Z",
		"isCrossRepository": true,
		"body":              "b",
		"additions":         4,
		"deletions":         2,
		"changedFiles":      1,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Shape = %#v, want %#v", got, want)
	}
}
