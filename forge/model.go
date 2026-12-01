// Package forge defines the forge-agnostic change model and the Provider
// interface. It holds no forge-specific types: provider packages translate
// their wire formats into these.
package forge

import (
	"encoding/hex"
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
	// Commits is set only on responses that asked for it, never in cached values.
	Commits []Commit `json:"commits,omitempty"`
}

func (c Change) IsOpen() bool { return c.State == StateOpen }

func (c Change) IsTerminal() bool { return c.State == StateMerged || c.State == StateClosed }

// Commit is one commit on a change's branch, oldest first, as gh's --json
// commits reports it. Authors holds every author of the commit, so a
// co-authored commit lists more than one.
type Commit struct {
	OID             string         `json:"oid"`
	MessageHeadline string         `json:"messageHeadline"`
	MessageBody     string         `json:"messageBody"`
	CommittedDate   time.Time      `json:"committedDate"`
	AuthoredDate    time.Time      `json:"authoredDate"`
	Authors         []CommitAuthor `json:"authors"`
}

// CommitAuthor is one author of a commit; ID and Login are empty when GitHub
// cannot match the author to a user.
type CommitAuthor struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Name  string `json:"name"`
	Email string `json:"email"`
}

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

// Run is one GitHub Actions workflow run. Status and Conclusion are lowercase
// as the forge sends them; Conclusion is empty until the run completes.
type Run struct {
	ID           int64     `json:"id"`
	Name         string    `json:"name"`
	WorkflowID   int64     `json:"workflowId"`
	WorkflowPath string    `json:"workflowPath"`
	DisplayTitle string    `json:"displayTitle"`
	Event        string    `json:"event"`
	Status       string    `json:"status"`
	Conclusion   string    `json:"conclusion"`
	Branch       string    `json:"branch"`
	SHA          string    `json:"sha"`
	Number       int       `json:"number"`
	Attempt      int       `json:"attempt"`
	URL          string    `json:"url"`
	Actor        string    `json:"actor"`
	CreatedAt    time.Time `json:"createdAt"`
	StartedAt    time.Time `json:"startedAt,omitzero"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

func (r Run) IsCompleted() bool { return r.Status == "completed" }

// RunList is a repo's or branch's runs, newest first, at most 100. Truncated
// means the forge holds more than Runs.
type RunList struct {
	Runs      []Run `json:"runs"`
	Truncated bool  `json:"truncated"`
}

type JobStep struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  string    `json:"conclusion"`
	Number      int       `json:"number"`
	StartedAt   time.Time `json:"startedAt,omitzero"`
	CompletedAt time.Time `json:"completedAt,omitzero"`
}

// Job is one job of a workflow run. RunnerName is empty while no runner has
// picked the job up.
type Job struct {
	ID              int64     `json:"id"`
	RunID           int64     `json:"runId"`
	RunAttempt      int       `json:"runAttempt"`
	Name            string    `json:"name"`
	Status          string    `json:"status"`
	Conclusion      string    `json:"conclusion"`
	SHA             string    `json:"sha"`
	URL             string    `json:"url"`
	RunnerID        int64     `json:"runnerId"`
	RunnerName      string    `json:"runnerName"`
	RunnerGroupName string    `json:"runnerGroupName"`
	Labels          []string  `json:"labels"`
	CreatedAt       time.Time `json:"createdAt"`
	StartedAt       time.Time `json:"startedAt,omitzero"`
	CompletedAt     time.Time `json:"completedAt,omitzero"`
	Steps           []JobStep `json:"steps"`
}

// RefChecks is the commit checks behind a named ref. Ref is as asked and SHA
// is the commit it resolved to.
type RefChecks struct {
	Repo   RepoRef `json:"repo"`
	Ref    string  `json:"ref"`
	SHA    string  `json:"sha"`
	Checks Checks  `json:"checks"`
}

// NormalizeRef strips one leading refs/heads/ or refs/tags/ so that the full
// and short forms of a branch or tag name match the same runs. Ref checks do
// not normalize: they keep the ref as given.
func NormalizeRef(s string) string {
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if rest, ok := strings.CutPrefix(s, prefix); ok {
			return rest
		}
	}
	return s
}

// IsBranchName reports whether ref can name a branch. HEAD and commit SHAs
// cannot, so their runs are not tied to a branch.
func IsBranchName(ref string) bool {
	if ref == "" || ref == "HEAD" {
		return false
	}
	if len(ref) == 40 {
		if _, err := hex.DecodeString(ref); err == nil {
			return false
		}
	}
	return true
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
