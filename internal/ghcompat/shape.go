// Package ghcompat serves a subset of `gh pr view` / `gh pr list` from the
// forged daemon, falling back to the real gh for everything else.
package ghcompat

import (
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/noamsto/forged/forge"
)

// fieldShapers is the single table of supported --json fields: Parse
// validates against its keys and Shape renders through its values.
var fieldShapers = map[string]func(forge.Change) any{
	"number":           func(c forge.Change) any { return c.Number },
	"url":              func(c forge.Change) any { return c.URL },
	"title":            func(c forge.Change) any { return c.Title },
	"state":            func(c forge.Change) any { return strings.ToUpper(string(c.State)) },
	"isDraft":          func(c forge.Change) any { return c.Draft },
	"headRefName":      func(c forge.Change) any { return c.Head.Ref },
	"headRefOid":       func(c forge.Change) any { return c.Head.SHA },
	"baseRefName":      func(c forge.Change) any { return c.Base.Ref },
	"mergeable":        func(c forge.Change) any { return shapeMergeable(c.Mergeable) },
	"mergeStateStatus": func(c forge.Change) any { return strings.ToUpper(c.MergeState) },
	"reviewDecision":   func(c forge.Change) any { return shapeReviewDecision(c.ReviewDecision) },
	"statusCheckRollup": func(c forge.Change) any {
		return shapeRollup(c.Checks.Runs)
	},
	"autoMergeRequest": func(c forge.Change) any { return shapeAutoMerge(c.AutoMerge) },
	"updatedAt":        func(c forge.Change) any { return formatTime(c.UpdatedAt) },
	"author":           func(c forge.Change) any { return shapeActor(c.Author) },
	"id":               func(c forge.Change) any { return c.ID },
	"labels":           func(c forge.Change) any { return shapeLabels(c.Labels) },
	"assignees": func(c forge.Change) any {
		out := make([]any, 0, len(c.Assignees))
		for _, a := range c.Assignees {
			out = append(out, shapeActor(a))
		}
		return out
	},
	"mergedAt":          func(c forge.Change) any { return optTime(c.MergedAt) },
	"closedAt":          func(c forge.Change) any { return optTime(c.ClosedAt) },
	"isCrossRepository": func(c forge.Change) any { return c.IsCrossRepository },
	"body":              func(c forge.Change) any { return c.Body },
	"additions":         func(c forge.Change) any { return c.Additions },
	"deletions":         func(c forge.Change) any { return c.Deletions },
	"changedFiles":      func(c forge.Change) any { return c.ChangedFiles },
	"createdAt":         func(c forge.Change) any { return formatTime(c.CreatedAt) },
	"baseRefOid":        func(c forge.Change) any { return c.Base.SHA },
	"mergeCommit":       func(c forge.Change) any { return shapeMergeCommit(c.MergeCommit) },
	"latestReviews":     func(c forge.Change) any { return shapeReviews(c.Reviews) },
	"reviews":           func(c forge.Change) any { return shapeReviews(conversation(c).Reviews) },
	"comments":          func(c forge.Change) any { return shapeComments(conversation(c).Comments) },
	"commits":           func(c forge.Change) any { return shapeCommits(c.Commits) },
	"closingIssuesReferences": func(c forge.Change) any {
		out := make([]any, 0, len(c.ClosingIssues))
		for _, i := range c.ClosingIssues {
			out = append(out, map[string]any{
				"id":     i.ID,
				"number": i.Number,
				"url":    i.URL,
				"repository": map[string]any{
					"id":    i.RepoID,
					"name":  i.Repo.Name,
					"owner": map[string]any{"id": i.OwnerID, "login": i.Repo.Owner},
				},
			})
		}
		return out
	},

	// Forged extensions: gh has no such fields, so these exist only here and
	// never fall back to gh.
	"reviewThreads": func(c forge.Change) any { return shapeThreads(conversation(c).ReviewThreads) },
	"checkRuns":     func(c forge.Change) any { return shapeCheckRuns(c.Checks.Runs) },
}

// forgedOnlyFields are the fields in fieldShapers that gh cannot answer.
var forgedOnlyFields = map[string]bool{"reviewThreads": true, "checkRuns": true}

// Shape renders the requested fields of c in gh's --json shape.
func Shape(c forge.Change, fields []string) map[string]any {
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if shape, ok := fieldShapers[f]; ok {
			out[f] = shape(c)
		}
	}
	return out
}

// SelectList filters by state ("all" keeps everything), orders by number
// descending and truncates to limit.
func SelectList(cs []forge.Change, state string, limit int) []forge.Change {
	return forge.SelectChanges(cs, state, limit)
}

// Encode writes v as gh does: compact with sorted keys, HTML unescaped; a TTY
// gets two-space indentation.
func Encode(w io.Writer, v any, tty bool) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if tty {
		enc.SetIndent("", "  ")
	}
	return enc.Encode(v)
}

func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// optTime renders gh's null for an unset timestamp.
func optTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return formatTime(t)
}

func shapeLabels(ls []forge.Label) []any {
	out := make([]any, 0, len(ls))
	for _, l := range ls {
		out = append(out, map[string]any{"name": l.Name, "color": l.Color})
	}
	return out
}

func shapeMergeable(m forge.Mergeable) string {
	switch m {
	case forge.MergeableClean:
		return "MERGEABLE"
	case forge.MergeableConflict:
		return "CONFLICTING"
	default:
		return "UNKNOWN"
	}
}

func shapeReviewDecision(d forge.ReviewDecision) string {
	if d == forge.ReviewNone {
		return ""
	}
	return strings.ToUpper(string(d))
}

func shapeActor(a forge.Actor) map[string]any {
	if a.IsBot {
		return map[string]any{"is_bot": true, "login": "app/" + a.Login}
	}
	return map[string]any{"id": a.ID, "is_bot": false, "login": a.Login, "name": a.Name}
}

func shapeRollup(runs []forge.CheckRun) []any {
	out := make([]any, 0, len(runs))
	for _, r := range runs {
		if r.Kind == "status" {
			state := r.Conclusion
			if state == "" {
				state = r.Status
			}
			out = append(out, map[string]any{
				"__typename": "StatusContext",
				"context":    r.Name,
				"state":      strings.ToUpper(state),
				"targetUrl":  r.URL,
				"startedAt":  formatTime(r.StartedAt),
			})
			continue
		}
		out = append(out, map[string]any{
			"__typename":   "CheckRun",
			"name":         r.Name,
			"workflowName": r.Workflow,
			"status":       strings.ToUpper(r.Status),
			"conclusion":   strings.ToUpper(r.Conclusion),
			"startedAt":    formatTime(r.StartedAt),
			"completedAt":  formatTime(r.CompletedAt),
			"detailsUrl":   r.URL,
		})
	}
	return out
}

func shapeAutoMerge(a *forge.AutoMerge) any {
	if a == nil {
		return nil
	}
	return map[string]any{
		"authorEmail":    a.AuthorEmail,
		"commitBody":     a.CommitBody,
		"commitHeadline": a.CommitHeadline,
		"mergeMethod":    strings.ToUpper(a.Method),
		"enabledAt":      formatTime(a.EnabledAt),
		"enabledBy":      shapeActor(a.EnabledBy),
	}
}

func conversation(c forge.Change) forge.Conversation {
	if c.Conversation == nil {
		return forge.Conversation{}
	}
	return *c.Conversation
}

func shapeMergeCommit(oid string) any {
	if oid == "" {
		return nil
	}
	return map[string]any{"oid": oid}
}

// shapeLogin is gh's author object for reviews and comments: the bare login,
// bots without the "app/" prefix shapeActor adds.
func shapeLogin(a forge.Actor) map[string]any { return map[string]any{"login": a.Login} }

// shapeReviews emits gh's PullRequestReview keys except includesCreatedEdit
// and reactionGroups, which the read model does not carry.
func shapeReviews(rs []forge.Review) []any {
	out := make([]any, 0, len(rs))
	for _, r := range rs {
		out = append(out, map[string]any{
			"id":                r.ID,
			"author":            shapeLogin(r.Author),
			"authorAssociation": r.AuthorAssociation,
			"body":              r.Body,
			"commit":            map[string]any{"oid": r.CommitOID},
			"state":             strings.ToUpper(r.State),
			"submittedAt":       optTime(r.SubmittedAt),
		})
	}
	return out
}

// shapeComments emits gh's issue-comment keys except includesCreatedEdit,
// isMinimized, minimizedReason, reactionGroups and viewerDidAuthor, which the
// read model does not carry.
func shapeComments(cs []forge.Comment) []any {
	out := make([]any, 0, len(cs))
	for _, c := range cs {
		out = append(out, map[string]any{
			"id":                c.ID,
			"author":            shapeLogin(c.Author),
			"authorAssociation": c.AuthorAssociation,
			"body":              c.Body,
			"createdAt":         formatTime(c.CreatedAt),
			"url":               c.URL,
		})
	}
	return out
}

// shapeCommits emits gh's commit keys; a nil slice renders as [] because the
// read model carries no commits unless the response asked for them.
func shapeCommits(cs []forge.Commit) []any {
	out := make([]any, 0, len(cs))
	for _, c := range cs {
		authors := make([]any, 0, len(c.Authors))
		for _, a := range c.Authors {
			authors = append(authors, map[string]any{
				"id":    a.ID,
				"login": a.Login,
				"name":  a.Name,
				"email": a.Email,
			})
		}
		out = append(out, map[string]any{
			"oid":             c.OID,
			"messageHeadline": c.MessageHeadline,
			"messageBody":     c.MessageBody,
			"committedDate":   formatTime(c.CommittedDate),
			"authoredDate":    formatTime(c.AuthoredDate),
			"authors":         authors,
		})
	}
	return out
}

// optLine renders GraphQL's null for a thread line that is unset (outdated
// threads).
func optLine(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

func shapeThreads(ts []forge.ReviewThread) []any {
	out := make([]any, 0, len(ts))
	for _, t := range ts {
		var resolvedBy any
		if t.ResolvedBy != nil {
			resolvedBy = shapeLogin(*t.ResolvedBy)
		}
		out = append(out, map[string]any{
			"id":                t.ID,
			"isResolved":        t.Resolved,
			"isOutdated":        t.Outdated,
			"path":              t.Path,
			"line":              optLine(t.Line),
			"startLine":         optLine(t.StartLine),
			"resolvedBy":        resolvedBy,
			"comments":          shapeComments(t.Comments),
			"commentsTruncated": t.CommentsTruncated,
		})
	}
	return out
}

func shapeCheckRuns(runs []forge.CheckRun) []any {
	out := make([]any, 0, len(runs))
	for _, r := range runs {
		if r.Kind != "check" {
			continue
		}
		out = append(out, map[string]any{
			"id":             r.ID,
			"name":           r.Name,
			"workflowName":   r.Workflow,
			"status":         strings.ToUpper(r.Status),
			"conclusion":     strings.ToUpper(r.Conclusion),
			"detailsUrl":     r.URL,
			"workflowRunId":  r.RunID,
			"workflowRunUrl": r.RunURL,
			"jobId":          r.JobID,
		})
	}
	return out
}
