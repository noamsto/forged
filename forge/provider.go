package forge

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	ErrNotFound    = errors.New("forge: not found")
	ErrUnsupported = errors.New("forge: unsupported forge or host")
)

// RateLimitKind distinguishes GitHub's primary (hourly quota) limit from its
// secondary (burst or abuse) limits.
type RateLimitKind string

const (
	RateLimitPrimary   RateLimitKind = "primary"
	RateLimitSecondary RateLimitKind = "secondary"
)

// RateLimitError is returned (wrapped) when the forge rate-limits a request.
type RateLimitError struct {
	RetryAfter time.Time
	Kind       RateLimitKind
	// Resource is GitHub's X-RateLimit-Resource header; it may be empty.
	Resource string
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("forge: rate limited until %s", e.RetryAfter.Format(time.RFC3339))
}

// Budget is a provider's rate-limit budget as last observed.
type Budget struct {
	Resource   string
	Limit      int
	Remaining  int
	Used       int
	Reset      time.Time
	ObservedAt time.Time
}

type Capabilities struct {
	Events              bool
	ConditionalRequests bool
	MaxBatch            int
	// MaxChecksBatch is the refs per request that select checks; 0 means MaxBatch.
	MaxChecksBatch int
}

// FetchOptions selects optional field sets for a GetMany call.
type FetchOptions struct{ Checks bool }

type ChangeRef struct {
	Repo   RepoRef
	Number int
}

// Fetched is one GetMany result. Err is nil, ErrNotFound (definitive absence),
// or the repo/transport error for that ref.
type Fetched struct {
	Change Change
	Err    error
}

type ProbeResult struct{ Changed bool }

type Provider interface {
	Capabilities() Capabilities
	ListOpen(ctx context.Context, r RepoRef) ([]Change, error)
	// Get returns ErrNotFound when the change is absent.
	Get(ctx context.Context, r RepoRef, number int) (Change, error)
	// GetMany has every requested ref present unless err != nil (whole call failed).
	GetMany(ctx context.Context, refs []ChangeRef, o FetchOptions) (map[ChangeRef]Fetched, error)
	ByBranch(ctx context.Context, r RepoRef, branch string) ([]Change, error)
	// Search limit is at most 100.
	Search(ctx context.Context, query string, limit int) ([]Change, error)
	// Probe reports Changed=true when there is no baseline.
	Probe(ctx context.Context, r RepoRef) (ProbeResult, error)
}

// EventSource is an optional push seam; a tick means "mark hot and refetch".
type EventSource interface {
	Subscribe(ctx context.Context, ref ChangeRef) (<-chan struct{}, error)
}

// ConversationResult is one Conversations result. Err is nil, ErrNotFound
// (definitive absence), or the repo/transport error for that ref.
type ConversationResult struct {
	Conversation Conversation
	Err          error
}

// ConversationProvider is an optional capability: providers that cannot read
// discussions simply do not implement it.
type ConversationProvider interface {
	// Conversations has every requested ref present unless err != nil (whole call failed).
	Conversations(ctx context.Context, refs []ChangeRef) (map[ChangeRef]ConversationResult, error)
}

// CommitsResult is one Commits result. Err is nil, ErrNotFound (definitive
// absence), or the repo/transport error for that ref.
type CommitsResult struct {
	Commits []Commit
	Err     error
}

// CommitsProvider is an optional capability: providers that cannot read a
// change's commits simply do not implement it.
type CommitsProvider interface {
	// Commits has every requested ref present unless err != nil (whole call failed).
	Commits(ctx context.Context, refs []ChangeRef) (map[ChangeRef]CommitsResult, error)
}

// ViewerProvider is an optional capability: Viewer returns the login of the
// authenticated user.
type ViewerProvider interface {
	Viewer(ctx context.Context) (string, error)
}

// BudgetProvider is an optional capability: the latest rate-limit budget the
// provider observed, false before any.
type BudgetProvider interface {
	Budget() (Budget, bool)
}

// RESTBudgetProvider is an optional capability: the latest REST rate-limit
// budget, kept apart from the GraphQL one, false before any.
type RESTBudgetProvider interface {
	RESTBudget() (Budget, bool)
}

// ActionsProvider is an optional capability: providers without GitHub Actions
// simply do not implement it. An absent ref, run or job returns ErrNotFound.
type ActionsProvider interface {
	RefChecks(ctx context.Context, r RepoRef, ref string) (RefChecks, error)
	// Runs returns at most 100 runs, newest first; branch "" means all branches.
	Runs(ctx context.Context, r RepoRef, branch string) (RunList, error)
	Run(ctx context.Context, r RepoRef, id int64) (Run, error)
	Job(ctx context.Context, r RepoRef, id int64) (Job, error)
}
