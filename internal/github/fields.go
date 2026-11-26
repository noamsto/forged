package github

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/noamsto/forged/forge"
)

const changeFields = `id number url title author{__typename login ...on User{id name}} state isDraft headRefName headRefOid baseRefName mergeable mergeStateStatus reviewDecision updatedAt mergedAt closedAt isCrossRepository body additions deletions changedFiles ` +
	`labels(first:50){nodes{name color}} assignees(first:20){nodes{__typename login ...on User{id name}}} ` +
	`latestReviews(first:20){nodes{author{__typename login ...on User{id name}} state submittedAt}} ` +
	`autoMergeRequest{authorEmail commitBody commitHeadline mergeMethod enabledAt enabledBy{login ...on User{id name}}} ` +
	`commits(last:1){nodes{commit{statusCheckRollup{state contexts(first:100){pageInfo{hasNextPage} nodes{__typename ` +
	`...on CheckRun{name status conclusion startedAt completedAt detailsUrl checkSuite{workflowRun{workflow{name}}}} ` +
	`...on StatusContext{context state targetUrl createdAt}}}}}}}`

type wireActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
	ID       string `json:"id"`
	Name     string `json:"name"`
}

type wireContext struct {
	Typename    string     `json:"__typename"`
	Name        string     `json:"name"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   *time.Time `json:"startedAt"`
	CompletedAt *time.Time `json:"completedAt"`
	DetailsURL  string     `json:"detailsUrl"`
	CheckSuite  struct {
		WorkflowRun *struct {
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
	Context   string     `json:"context"`
	State     string     `json:"state"`
	TargetURL string     `json:"targetUrl"`
	CreatedAt *time.Time `json:"createdAt"`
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
	UpdatedAt         time.Time  `json:"updatedAt"`
	MergedAt          *time.Time `json:"mergedAt"`
	ClosedAt          *time.Time `json:"closedAt"`
	IsCrossRepository bool       `json:"isCrossRepository"`
	Body              string     `json:"body"`
	Additions         int        `json:"additions"`
	Deletions         int        `json:"deletions"`
	ChangedFiles      int        `json:"changedFiles"`
	Labels            struct {
		Nodes []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"nodes"`
	} `json:"labels"`
	Assignees struct {
		Nodes []*wireActor `json:"nodes"`
	} `json:"assignees"`
	LatestReviews struct {
		Nodes []struct {
			Author      *wireActor `json:"author"`
			State       string     `json:"state"`
			SubmittedAt time.Time  `json:"submittedAt"`
		} `json:"nodes"`
	} `json:"latestReviews"`
	AutoMergeRequest *struct {
		AuthorEmail    *string    `json:"authorEmail"`
		CommitBody     *string    `json:"commitBody"`
		CommitHeadline *string    `json:"commitHeadline"`
		MergeMethod    string     `json:"mergeMethod"`
		EnabledAt      *time.Time `json:"enabledAt"`
		EnabledBy      *wireActor `json:"enabledBy"`
	} `json:"autoMergeRequest"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				StatusCheckRollup *struct {
					State    string `json:"state"`
					Contexts struct {
						PageInfo struct {
							HasNextPage bool `json:"hasNextPage"`
						} `json:"pageInfo"`
						Nodes []wireContext `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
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
	c.Head.Ref, c.Head.SHA, c.Base.Ref = w.HeadRefName, w.HeadRefOid, w.BaseRefName
	for _, l := range w.Labels.Nodes {
		c.Labels = append(c.Labels, forge.Label{Name: l.Name, Color: l.Color})
	}
	for _, a := range w.Assignees.Nodes {
		if a != nil {
			c.Assignees = append(c.Assignees, mapActor(a))
		}
	}
	for _, r := range w.LatestReviews.Nodes {
		c.Reviews = append(c.Reviews, forge.Review{Author: mapActor(r.Author), State: strings.ToLower(r.State), SubmittedAt: r.SubmittedAt})
	}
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
	if len(w.Commits.Nodes) > 0 {
		if r := w.Commits.Nodes[0].Commit.StatusCheckRollup; r != nil {
			c.Checks.Rollup = mapRollup(r.State)
			c.Checks.Truncated = r.Contexts.PageInfo.HasNextPage
			for _, n := range r.Contexts.Nodes {
				c.Checks.Runs = append(c.Checks.Runs, mapRun(n))
			}
		}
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
	}
	if wr := n.CheckSuite.WorkflowRun; wr != nil {
		run.Workflow = wr.Workflow.Name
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
