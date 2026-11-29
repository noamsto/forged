package ghcompat

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

// threadedChange is a merged change with every field the conversation and
// check-run extensions read.
func threadedChange() forge.Change {
	c := refUser()
	c.CreatedAt = ts("2026-11-20T09:00:00Z")
	c.Base.SHA = "4f2cfe92e3499f8581bf39db77e0a1431fa7b55c"
	c.MergeCommit = "63837fb778d6a39f02be0ce76ff89f2bc8d74bdc"
	c.ClosingIssues = []forge.IssueRef{{
		ID: "I_1", Number: 212, URL: "https://github.com/noamsto/prdash/issues/212", Title: "launch outside a repo",
		State: forge.StateClosed, Repo: forge.RepoRef{Owner: "noamsto", Name: "prdash"}, RepoID: "R_1", OwnerID: "U_1",
	}}
	c.Checks.Runs[0].ID, c.Checks.Runs[0].JobID, c.Checks.Runs[0].RunID = 137771730030, 137771730030, 45197482936
	c.Checks.Runs[0].RunURL = "https://github.com/noamsto/prdash/actions/runs/45197482936"
	c.Checks.Runs = append(c.Checks.Runs,
		forge.CheckRun{Kind: "status", Name: "ci/legacy", Status: "completed", Conclusion: "failure", URL: "https://ci.example/1"},
		forge.CheckRun{
			Kind: "check", Name: "lint", Workflow: "Lint", Status: "in_progress",
			URL: "https://github.com/noamsto/prdash/actions/runs/45197482937/job/137771730031",
			ID:  137771730031, RunID: 45197482937, RunURL: "https://github.com/noamsto/prdash/actions/runs/45197482937", JobID: 137771730031,
		})
	ada := forge.Actor{Login: "ada", Name: "Ada", ID: "U_2"}
	bot := forge.Actor{Login: "copilot-pull-request-reviewer", IsBot: true}
	c.Conversation = &forge.Conversation{
		ReviewThreads: []forge.ReviewThread{
			{
				ID: "PRRT_1", Resolved: true, Outdated: true, Path: "main.go", Line: 0, StartLine: 0,
				ResolvedBy: &forge.Actor{Login: "ada"},
				Comments: []forge.Comment{{
					ID: "PRRC_1", Author: bot, Body: "nit", URL: "https://github.com/noamsto/prdash/pull/213#discussion_r1",
					CreatedAt: ts("2026-11-21T10:00:00Z"), UpdatedAt: ts("2026-11-21T10:00:01Z"), AuthorAssociation: "CONTRIBUTOR",
				}},
			},
			{ID: "PRRT_2", Path: "a/b.go", Line: 12, StartLine: 10, Comments: []forge.Comment{}, CommentsTruncated: true},
		},
		Comments: []forge.Comment{{
			ID: "IC_1", Author: ada, Body: "merged", URL: "https://github.com/noamsto/prdash/pull/213#issuecomment-1",
			CreatedAt: ts("2026-11-23T16:00:00Z"), AuthorAssociation: "OWNER",
		}},
		Reviews: []forge.Review{{
			ID: "PRR_1", Author: bot, State: "commented", Body: "overview", SubmittedAt: ts("2026-11-21T10:00:00Z"),
			AuthorAssociation: "CONTRIBUTOR", CommitOID: "29013b709fc074e90edbca22f58c82fafe10f73c",
		}},
	}
	c.Reviews = []forge.Review{c.Conversation.Reviews[0]}
	return c
}

func TestGoldenReviewThreadsAndCheckRuns(t *testing.T) {
	t.Run("view_review_threads", func(t *testing.T) {
		checkGolden(t, "view_review_threads.golden", Shape(threadedChange(), []string{"reviewThreads"}))
	})
	t.Run("view_check_runs", func(t *testing.T) {
		checkGolden(t, "view_check_runs.golden", Shape(threadedChange(), []string{"checkRuns"}))
	})
}

func TestShapeGhNamedAdditions(t *testing.T) {
	c := threadedChange()
	got := normalize(t, Shape(c, []string{"createdAt", "baseRefOid", "mergeCommit", "closingIssuesReferences", "latestReviews", "reviews", "comments"}))
	want := map[string]any{
		"createdAt":   "2026-11-20T09:00:00Z",
		"baseRefOid":  "4f2cfe92e3499f8581bf39db77e0a1431fa7b55c",
		"mergeCommit": map[string]any{"oid": "63837fb778d6a39f02be0ce76ff89f2bc8d74bdc"},
		"closingIssuesReferences": []any{map[string]any{
			"id": "I_1", "number": 212.0, "url": "https://github.com/noamsto/prdash/issues/212",
			"repository": map[string]any{"id": "R_1", "name": "prdash", "owner": map[string]any{"id": "U_1", "login": "noamsto"}},
		}},
		"latestReviews": []any{map[string]any{
			"id": "PRR_1", "author": map[string]any{"login": "copilot-pull-request-reviewer"}, "authorAssociation": "CONTRIBUTOR",
			"body": "overview", "commit": map[string]any{"oid": "29013b709fc074e90edbca22f58c82fafe10f73c"},
			"state": "COMMENTED", "submittedAt": "2026-11-21T10:00:00Z",
		}},
		"comments": []any{map[string]any{
			"id": "IC_1", "author": map[string]any{"login": "ada"}, "authorAssociation": "OWNER", "body": "merged",
			"createdAt": "2026-11-23T16:00:00Z", "url": "https://github.com/noamsto/prdash/pull/213#issuecomment-1",
		}},
	}
	want["reviews"] = want["latestReviews"]
	if !reflect.DeepEqual(got, want) {
		gb, _ := json.MarshalIndent(got, "", " ")
		wb, _ := json.MarshalIndent(want, "", " ")
		t.Errorf("got\n%s\nwant\n%s", gb, wb)
	}
}

func TestShapeEmptyAdditions(t *testing.T) {
	c := newChange("r", "github.com", 1)
	b, err := json.Marshal(Shape(c, []string{"mergeCommit", "closingIssuesReferences", "latestReviews", "reviews", "comments", "reviewThreads", "checkRuns"}))
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"checkRuns":[],"closingIssuesReferences":[],"comments":[],"latestReviews":[],"mergeCommit":null,"reviewThreads":[],"reviews":[]}`
	if string(b) != want {
		t.Errorf("got %s\nwant %s", b, want)
	}
}

func TestServable(t *testing.T) {
	fresh := func(mut func(*forge.Change)) forge.Change {
		c := threadedChange()
		mut(&c)
		return c
	}
	stale := func(c *forge.Change) { c.CreatedAt = time.Time{} }
	tests := []struct {
		name   string
		change forge.Change
		fields string
		ok     bool
	}{
		{"complete", threadedChange(), "createdAt,baseRefOid,mergeCommit,closingIssuesReferences,checkRuns,comments,reviews,reviewThreads,latestReviews,statusCheckRollup", true},
		{"old data, old field", fresh(stale), "number,statusCheckRollup", true},
		{"old data, createdAt", fresh(stale), "createdAt", false},
		{"old data, baseRefOid", fresh(stale), "baseRefOid", false},
		{"old data, mergeCommit", fresh(stale), "mergeCommit", false},
		{"old data, closing issues", fresh(stale), "closingIssuesReferences", false},
		{"old data, checkRuns", fresh(stale), "checkRuns", false},
		{"old data, comments", fresh(stale), "comments", false},
		{"old data, reviews", fresh(stale), "reviews", false},
		{"old data, reviewThreads", fresh(stale), "reviewThreads", false},
		{"old data, latestReviews", fresh(stale), "latestReviews", false},
		{"rollup truncated", fresh(func(c *forge.Change) { c.Checks.Truncated = true }), "statusCheckRollup", false},
		{"checkRuns truncated", fresh(func(c *forge.Change) { c.Checks.Truncated = true }), "checkRuns", false},
		{"truncated rollup, unrelated field", fresh(func(c *forge.Change) { c.Checks.Truncated = true }), "number", true},
		{"closing issues truncated", fresh(func(c *forge.Change) { c.ClosingIssuesTruncated = true }), "closingIssuesReferences", false},
		{"latestReviews truncated", fresh(func(c *forge.Change) { c.ReviewsTruncated = true }), "latestReviews", false},
		{"latestReviews truncated, reviews", fresh(func(c *forge.Change) { c.ReviewsTruncated = true }), "reviews", true},
		{"conversation missing, comments", fresh(func(c *forge.Change) { c.Conversation = nil }), "comments", false},
		{"conversation missing, reviews", fresh(func(c *forge.Change) { c.Conversation = nil }), "reviews", false},
		{"conversation missing, reviewThreads", fresh(func(c *forge.Change) { c.Conversation = nil }), "reviewThreads", false},
		{"conversation missing, unrelated", fresh(func(c *forge.Change) { c.Conversation = nil }), "number", true},
		{"threads truncated", fresh(func(c *forge.Change) { c.Conversation.ThreadsTruncated = true }), "reviewThreads", false},
		{"threads truncated, comments", fresh(func(c *forge.Change) { c.Conversation.ThreadsTruncated = true }), "comments", true},
		{"comments truncated", fresh(func(c *forge.Change) { c.Conversation.CommentsTruncated = true }), "comments", false},
		{"reviews truncated", fresh(func(c *forge.Change) { c.Conversation.ReviewsTruncated = true }), "reviews", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := servable(tt.change, fields(tt.fields))
			if (err == nil) != tt.ok {
				t.Errorf("servable err = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}
