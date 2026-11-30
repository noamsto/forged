// Package forge defines the forge-agnostic change model and the Provider
// interface. It holds no forge-specific types: provider packages translate
// their wire formats into these.
package forge

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	forgeGitHub = "github"
	hostGitHub  = "github.com"
)

type RepoRef struct {
	Forge string `json:"forge"`
	Host  string `json:"host"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

func (r RepoRef) String() string { return r.Host + "/" + r.Owner + "/" + r.Name }

// ParseRepo accepts "owner/name" (host defaults to github.com) or "host/owner/name".
func ParseRepo(s string) (RepoRef, error) {
	parts := strings.Split(s, "/")
	host := hostGitHub
	switch len(parts) {
	case 2:
	case 3:
		host, parts = parts[0], parts[1:]
	default:
		return RepoRef{}, fmt.Errorf("invalid repo %q: want owner/name or host/owner/name", s)
	}
	if host == "" || parts[0] == "" || parts[1] == "" {
		return RepoRef{}, fmt.Errorf("invalid repo %q: empty component", s)
	}
	return RepoRef{Forge: forgeGitHub, Host: host, Owner: parts[0], Name: parts[1]}, nil
}

type State string

const (
	StateOpen   State = "open"
	StateClosed State = "closed"
	StateMerged State = "merged"
)

type Mergeable string

const (
	MergeableClean    Mergeable = "clean"
	MergeableConflict Mergeable = "conflict"
	MergeableUnknown  Mergeable = "unknown"
)

type ReviewDecision string

const (
	ReviewApproved         ReviewDecision = "approved"
	ReviewChangesRequested ReviewDecision = "changes_requested"
	ReviewRequired         ReviewDecision = "review_required"
	ReviewNone             ReviewDecision = "none"
)

type Rollup string

const (
	RollupPass    Rollup = "pass"
	RollupFail    Rollup = "fail"
	RollupPending Rollup = "pending"
	RollupNone    Rollup = "none"
)

type Actor struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	ID    string `json:"id"`
	IsBot bool   `json:"isBot"`
}

type Label struct {
	Name  string `json:"name"`
	Color string `json:"color"`
}

type Change struct {
	ID        string  `json:"id"`
	Repo      RepoRef `json:"repo"`
	Number    int     `json:"number"`
	URL       string  `json:"url"`
	Title     string  `json:"title"`
	Author    Actor   `json:"author"`
	State     State   `json:"state"`
	Draft     bool    `json:"draft"`
	Labels    []Label `json:"labels"`
	Assignees []Actor `json:"assignees,omitempty"`
	Head      struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
		SHA string `json:"sha,omitempty"`
	} `json:"base"`
	Mergeable        Mergeable      `json:"mergeable"`
	MergeState       string         `json:"mergeState"`
	ReviewDecision   ReviewDecision `json:"reviewDecision"`
	Checks           Checks         `json:"checks"`
	Reviews          []Review       `json:"reviews,omitempty"`
	AutoMerge        *AutoMerge     `json:"autoMerge,omitempty"`
	Stack            *Stack         `json:"stack,omitempty"`
	ReviewsTruncated bool           `json:"reviewsTruncated,omitempty"`
	CreatedAt        time.Time      `json:"createdAt,omitzero"`
	UpdatedAt        time.Time      `json:"updatedAt"`
	MergedAt         time.Time      `json:"mergedAt,omitzero"`
	ClosedAt         time.Time      `json:"closedAt,omitzero"`

	IsCrossRepository bool   `json:"isCrossRepository,omitempty"`
	Body              string `json:"body,omitempty"`
	Additions         int    `json:"additions,omitempty"`
	Deletions         int    `json:"deletions,omitempty"`
	ChangedFiles      int    `json:"changedFiles,omitempty"`

	// MergeCommit is the merge commit oid; empty until merged.
	MergeCommit            string     `json:"mergeCommit,omitempty"`
	ClosingIssues          []IssueRef `json:"closingIssues,omitempty"`
	ClosingIssuesTruncated bool       `json:"closingIssuesTruncated,omitempty"`
	// Conversation is set only on responses that asked for it, never in cached values.
	Conversation *Conversation `json:"conversation,omitempty"`
}

func (c Change) IsOpen() bool { return c.State == StateOpen }

func (c Change) IsTerminal() bool { return c.State == StateMerged || c.State == StateClosed }

// Review is one submitted review; State is lowercase
// (approved|changes_requested|commented|dismissed|pending).
type Review struct {
	ID                string    `json:"id,omitempty"`
	Author            Actor     `json:"author"`
	State             string    `json:"state"`
	Body              string    `json:"body,omitempty"`
	SubmittedAt       time.Time `json:"submittedAt"`
	AuthorAssociation string    `json:"authorAssociation,omitempty"`
	CommitOID         string    `json:"commitOid,omitempty"`
}

type Checks struct {
	Rollup    Rollup     `json:"rollup"`
	Runs      []CheckRun `json:"runs"`
	Truncated bool       `json:"truncated"`
	Omitted   bool       `json:"omitted,omitempty"` // fetch did not select checks; Rollup "" and Runs empty
}

type CheckRun struct {
	Kind        string    `json:"kind"`
	Name        string    `json:"name"`
	Workflow    string    `json:"workflow"`
	URL         string    `json:"url"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"startedAt"`
	CompletedAt time.Time `json:"completedAt"`

	// The ids are zero when the forge does not report them (status contexts,
	// runs outside GitHub Actions).
	ID     int64  `json:"id,omitempty"`
	RunID  int64  `json:"runId,omitempty"`
	RunURL string `json:"runUrl,omitempty"`
	JobID  int64  `json:"jobId,omitempty"`
}

// ParseJobURL extracts the workflow run and job ids from a GitHub Actions job
// URL (https://host/owner/name/actions/runs/R/job/J); both are zero for any
// other URL.
func ParseJobURL(raw string) (runID, jobID int64) {
	u, err := url.Parse(raw)
	if err != nil {
		return 0, 0
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 7 || parts[2] != "actions" || parts[3] != "runs" || parts[5] != "job" {
		return 0, 0
	}
	runID, err = strconv.ParseInt(parts[4], 10, 64)
	if err != nil {
		return 0, 0
	}
	jobID, err = strconv.ParseInt(parts[6], 10, 64)
	if err != nil {
		return 0, 0
	}
	return runID, jobID
}

// IssueRef is an issue a change closes. The repo and owner node ids are kept
// so consumers can reproduce gh's nested repository object.
type IssueRef struct {
	ID      string  `json:"id"`
	Number  int     `json:"number"`
	URL     string  `json:"url"`
	Title   string  `json:"title"`
	State   State   `json:"state"`
	Repo    RepoRef `json:"repo"`
	RepoID  string  `json:"repoId,omitempty"`
	OwnerID string  `json:"ownerId,omitempty"`
}

// Conversation is the discussion on a change: review threads, issue comments
// and every review (not only each reviewer's latest). A Truncated flag means
// the forge had more than the provider fetched.
type Conversation struct {
	ReviewThreads     []ReviewThread `json:"reviewThreads"`
	Comments          []Comment      `json:"comments"`
	Reviews           []Review       `json:"reviews"`
	ThreadsTruncated  bool           `json:"threadsTruncated,omitempty"`
	CommentsTruncated bool           `json:"commentsTruncated,omitempty"`
	ReviewsTruncated  bool           `json:"reviewsTruncated,omitempty"`
}

type ReviewThread struct {
	ID                string    `json:"id"`
	Resolved          bool      `json:"resolved"`
	Outdated          bool      `json:"outdated"`
	ResolvedBy        *Actor    `json:"resolvedBy,omitempty"`
	Path              string    `json:"path"`
	Line              int       `json:"line,omitempty"`
	StartLine         int       `json:"startLine,omitempty"`
	Comments          []Comment `json:"comments"`
	CommentsTruncated bool      `json:"commentsTruncated,omitempty"`
}

type Comment struct {
	ID                string    `json:"id"`
	Author            Actor     `json:"author"`
	Body              string    `json:"body"`
	URL               string    `json:"url"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	AuthorAssociation string    `json:"authorAssociation,omitempty"`
}

// Stack describes the GitHub stack a change belongs to; nil when not stacked.
type Stack struct {
	Number   int    `json:"number"`
	Size     int    `json:"size"`
	BaseRef  string `json:"baseRef"`
	Position int    `json:"position"`
}

type AutoMerge struct {
	Method         string    `json:"method"`
	EnabledAt      time.Time `json:"enabledAt"`
	EnabledBy      Actor     `json:"enabledBy"`
	AuthorEmail    *string   `json:"authorEmail,omitempty"`
	CommitHeadline *string   `json:"commitHeadline,omitempty"`
	CommitBody     *string   `json:"commitBody,omitempty"`
}
