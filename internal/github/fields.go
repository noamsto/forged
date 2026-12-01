package github

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/noamsto/forged/forge"
)

const lightFields = `id number url title author{__typename login ...on User{id name}} state isDraft headRefName headRefOid baseRefName mergeable mergeStateStatus reviewDecision createdAt updatedAt mergedAt closedAt isCrossRepository body additions deletions changedFiles baseRefOid mergeCommit{oid} stack{number size baseRefName} stackEntry{position} ` +
	`labels(first:50){nodes{name color}} assignees(first:20){nodes{__typename login ...on User{id name}}} ` +
	`latestReviews(first:20){pageInfo{hasNextPage} nodes{id author{__typename login ...on User{id name}} authorAssociation body state submittedAt commit{oid}}} ` +
	`closingIssuesReferences(first:50){pageInfo{hasNextPage} nodes{id number url title state repository{id name owner{id login}}}} ` +
	`autoMergeRequest{authorEmail commitBody commitHeadline mergeMethod enabledAt enabledBy{login ...on User{id name}}}`

const rollupSelection = `state contexts(first:100){pageInfo{hasNextPage} nodes{__typename ` +
	`...on CheckRun{databaseId name status conclusion startedAt completedAt detailsUrl checkSuite{workflowRun{databaseId url workflow{name}}}} ` +
	`...on StatusContext{context state targetUrl createdAt}}}`

const changeFields = lightFields + ` ` +
	`commits(last:1){nodes{commit{statusCheckRollup{` + rollupSelection + `}}}}`

type wireActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
	ID       string `json:"id"`
	Name     string `json:"name"`
}

type wireContext struct {
	Typename    string     `json:"__typename"`
	DatabaseID  int64      `json:"databaseId"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	DetailsURL  string     `json:"detailsUrl"`
	CheckSuite  struct {
		WorkflowRun *struct {
			DatabaseID int64  `json:"databaseId"`
			URL        string `json:"url"`
			Workflow   struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
	Context   string     `json:"context"`
	State     string     `json:"state"`
	TargetURL string     `json:"targetUrl"`
	CreatedAt *time.Time `json:"createdAt"`
}

type pageInfo struct {
	HasNextPage bool `json:"hasNextPage"`
}

type wireRollup struct {
	State    string `json:"state"`
	Contexts struct {
		PageInfo pageInfo      `json:"pageInfo"`
		Nodes    []wireContext `json:"nodes"`
	} `json:"contexts"`
}

// mapChecks maps a commit's rollup; a nil rollup means the commit has no checks.
func mapChecks(r *wireRollup) forge.Checks {
	if r == nil {
		return forge.Checks{Rollup: forge.RollupNone}
	}
	c := forge.Checks{Rollup: mapRollup(r.State), Truncated: r.Contexts.PageInfo.HasNextPage}
	for _, n := range r.Contexts.Nodes {
		c.Runs = append(c.Runs, mapRun(n))
	}
	return c
}

type wirePR struct {
	ID                string     `json:"id"`
	Number            int        `json:"number"`
	URL               string     `json:"url"`
	Title             string     `json:"title"`
	Author            *wireActor `json:"author"`
	State             string     `json:"state"`
	IsDraft           bool       `json:"isDraft"`
	HeadRefName       string     `json:"headRefName"`
	HeadRefOid        string     `json:"headRefOid"`
	BaseRefName       string     `json:"baseRefName"`
	Mergeable         string     `json:"mergeable"`
	MergeStateStatus  string     `json:"mergeStateStatus"`
	ReviewDecision    string     `json:"reviewDecision"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
	MergedAt          *time.Time `json:"mergedAt"`
	ClosedAt          *time.Time `json:"closedAt"`
	IsCrossRepository bool       `json:"isCrossRepository"`
	Body              string     `json:"body"`
	Additions         int        `json:"additions"`
	Deletions         int        `json:"deletions"`
	ChangedFiles      int        `json:"changedFiles"`
	BaseRefOid        string     `json:"baseRefOid"`
	MergeCommit       *struct {
		Oid string `json:"oid"`
	} `json:"mergeCommit"`
	Labels struct {
		Nodes []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"nodes"`
	} `json:"labels"`
	Assignees struct {
		Nodes []*wireActor `json:"nodes"`
	} `json:"assignees"`
	LatestReviews struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			ID                string     `json:"id"`
			Author            *wireActor `json:"author"`
			AuthorAssociation string     `json:"authorAssociation"`
			Body              string     `json:"body"`
			State             string     `json:"state"`
			SubmittedAt       time.Time  `json:"submittedAt"`
			Commit            *struct {
				Oid string `json:"oid"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"latestReviews"`
	ClosingIssuesReferences struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			ID         string `json:"id"`
			Number     int    `json:"number"`
			URL        string `json:"url"`
			Title      string `json:"title"`
			State      string `json:"state"`
			Repository struct {
				ID    string `json:"id"`
				Name  string `json:"name"`
				Owner struct {
					ID    string `json:"id"`
					Login string `json:"login"`
				} `json:"owner"`
			} `json:"repository"`
		} `json:"nodes"`
	} `json:"closingIssuesReferences"`
	AutoMergeRequest *struct {
		AuthorEmail    *string    `json:"authorEmail"`
		CommitBody     *string    `json:"commitBody"`
		CommitHeadline *string    `json:"commitHeadline"`
		MergeMethod    string     `json:"mergeMethod"`
		EnabledAt      *time.Time `json:"enabledAt"`
		EnabledBy      *wireActor `json:"enabledBy"`
	} `json:"autoMergeRequest"`
	Stack *struct {
		Number      int    `json:"number"`
		Size        int    `json:"size"`
		BaseRefName string `json:"baseRefName"`
	} `json:"stack"`
	StackEntry *struct {
		Position int `json:"position"`
	} `json:"stackEntry"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *wireRollup `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

// mapLightChange maps a node selected with lightFields: checks were not fetched.
func mapLightChange(repo forge.RepoRef, w wirePR) forge.Change {
	c := mapChange(repo, w)
	c.Checks = forge.Checks{Omitted: true}
	return c
}

func mapChange(repo forge.RepoRef, w wirePR) forge.Change {
	c := forge.Change{
		ID:             w.ID,
		Repo:           repo,
		Number:         w.Number,
		URL:            w.URL,
		Title:          w.Title,
		Author:         mapActor(w.Author),
		State:          forge.State(strings.ToLower(w.State)),
		Draft:          w.IsDraft,
		Mergeable:      mapMergeable(w.Mergeable),
		MergeState:     strings.ToLower(w.MergeStateStatus),
		ReviewDecision: mapReview(w.ReviewDecision),
		CreatedAt:      w.CreatedAt,
		UpdatedAt:      w.UpdatedAt,
		MergedAt:       timeOrZero(w.MergedAt),
		ClosedAt:       timeOrZero(w.ClosedAt),
		Body:           w.Body,
		Additions:      w.Additions,
		Deletions:      w.Deletions,
		ChangedFiles:   w.ChangedFiles,

		IsCrossRepository: w.IsCrossRepository,
		Checks:            forge.Checks{Rollup: forge.RollupNone},
	}
	c.Head.Ref, c.Head.SHA, c.Base.Ref, c.Base.SHA = w.HeadRefName, w.HeadRefOid, w.BaseRefName, w.BaseRefOid
	if w.MergeCommit != nil {
		c.MergeCommit = w.MergeCommit.Oid
	}
	for _, l := range w.Labels.Nodes {
		c.Labels = append(c.Labels, forge.Label{Name: l.Name, Color: l.Color})
	}
	for _, a := range w.Assignees.Nodes {
		if a != nil {
			c.Assignees = append(c.Assignees, mapActor(a))
		}
	}
	for _, r := range w.LatestReviews.Nodes {
		rv := forge.Review{
			ID:                r.ID,
			Author:            mapActor(r.Author),
			State:             strings.ToLower(r.State),
			Body:              r.Body,
			SubmittedAt:       r.SubmittedAt,
			AuthorAssociation: r.AuthorAssociation,
		}
		if r.Commit != nil {
			rv.CommitOID = r.Commit.Oid
		}
		c.Reviews = append(c.Reviews, rv)
	}
	c.ReviewsTruncated = w.LatestReviews.PageInfo.HasNextPage
	for _, n := range w.ClosingIssuesReferences.Nodes {
		c.ClosingIssues = append(c.ClosingIssues, forge.IssueRef{
			ID:      n.ID,
			Number:  n.Number,
			URL:     n.URL,
			Title:   n.Title,
			State:   forge.State(strings.ToLower(n.State)),
			Repo:    forge.RepoRef{Forge: repo.Forge, Host: repo.Host, Owner: n.Repository.Owner.Login, Name: n.Repository.Name},
			RepoID:  n.Repository.ID,
			OwnerID: n.Repository.Owner.ID,
		})
	}
	c.ClosingIssuesTruncated = w.ClosingIssuesReferences.PageInfo.HasNextPage
	if am := w.AutoMergeRequest; am != nil {
		c.AutoMerge = &forge.AutoMerge{
			Method:         strings.ToLower(am.MergeMethod),
			EnabledAt:      timeOrZero(am.EnabledAt),
			EnabledBy:      mapActor(am.EnabledBy),
			AuthorEmail:    am.AuthorEmail,
			CommitHeadline: am.CommitHeadline,
			CommitBody:     am.CommitBody,
		}
	}
	if s := w.Stack; s != nil {
		c.Stack = &forge.Stack{Number: s.Number, Size: s.Size, BaseRef: s.BaseRefName}
		if w.StackEntry != nil {
			c.Stack.Position = w.StackEntry.Position
		}
	}
	if len(w.Commits.Nodes) > 0 {
		c.Checks = mapChecks(w.Commits.Nodes[0].Commit.StatusCheckRollup)
	}
	return c
}

func mapActor(a *wireActor) forge.Actor {
	if a == nil {
		return forge.Actor{}
	}
	return forge.Actor{Login: a.Login, Name: a.Name, ID: a.ID, IsBot: a.Typename == "Bot"}
}

func mapMergeable(s string) forge.Mergeable {
	switch s {
	case "MERGEABLE":
		return forge.MergeableClean
	case "CONFLICTING":
		return forge.MergeableConflict
	default:
		return forge.MergeableUnknown
	}
}

func mapReview(s string) forge.ReviewDecision {
	if s == "" {
		return forge.ReviewNone
	}
	return forge.ReviewDecision(strings.ToLower(s))
}

func mapRollup(s string) forge.Rollup {
	switch s {
	case "SUCCESS":
		return forge.RollupPass
	case "FAILURE", "ERROR":
		return forge.RollupFail
	case "PENDING", "EXPECTED":
		return forge.RollupPending
	default:
		return forge.RollupNone
	}
}

func mapRun(n wireContext) forge.CheckRun {
	if n.Typename == "StatusContext" {
		run := forge.CheckRun{Kind: "status", Name: n.Context, URL: n.TargetURL, StartedAt: timeOrZero(n.CreatedAt)}
		switch n.State {
		case "PENDING", "EXPECTED":
			run.Status = "pending"
		default:
			run.Status, run.Conclusion = "completed", strings.ToLower(n.State)
		}
		return run
	}
	run := forge.CheckRun{
		Kind:        "check",
		Name:        n.Name,
		URL:         n.DetailsURL,
		Status:      strings.ToLower(n.Status),
		Conclusion:  strings.ToLower(n.Conclusion),
		StartedAt:   timeOrZero(n.StartedAt),
		CompletedAt: timeOrZero(n.CompletedAt),
		ID:          n.DatabaseID,
	}
	if wr := n.CheckSuite.WorkflowRun; wr != nil {
		run.Workflow = wr.Workflow.Name
		run.RunID, run.RunURL = wr.DatabaseID, wr.URL
		if urlRun, jobID := forge.ParseJobURL(n.DetailsURL); urlRun == wr.DatabaseID {
			run.JobID = jobID
		}
	}
	return run
}

func timeOrZero(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return *t
}

// repoFromURL derives the repo from a pull request URL (https://host/owner/name/pull/N).
func repoFromURL(raw string) (forge.RepoRef, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return forge.RepoRef{}, err
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 4 || parts[2] != "pull" {
		return forge.RepoRef{}, fmt.Errorf("unexpected pull request url %q", raw)
	}
	return forge.RepoRef{Forge: "github", Host: u.Host, Owner: parts[0], Name: parts[1]}, nil
}
