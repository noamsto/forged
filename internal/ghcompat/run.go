package ghcompat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/forged/client"
	"github.com/noamsto/forged/forge"
)

// Run serves a `gh pr view|list` invocation from the daemon and returns the
// exit code. Anything it cannot answer exactly is exec'd to the real gh.
func Run(args []string, stdout, stderr io.Writer, env func(string) string) int {
	req, fb := Parse(args)
	if fb != nil {
		return fallback(args, stderr, env, errors.New(fb.Reason))
	}
	err := serve(req, stdout, env)
	if err == nil {
		return 0
	}
	// An unmatched branch target is a plain gh answer, not a gap forged works
	// around: gh prints this and exits 1, so forged does too and never falls
	// back, not even when a fallback is allowed.
	var bn *branchNotFound
	if errors.As(err, &bn) {
		_, _ = fmt.Fprintf(stderr, "no pull requests found for branch %q\n", bn.branch)
		return 1
	}
	// gh rejects forged-only fields, so say why here instead of leaving the
	// user with gh's "Unknown JSON field".
	if f := firstForgedOnly(req.Fields); f != "" && env("FORGED_NO_FALLBACK") != "1" {
		_, _ = fmt.Fprintf(stderr, "forged: %v; %s is a forged extension that gh cannot serve\n", err, f)
	}
	return fallback(args, stderr, env, err)
}

func serve(req Request, stdout io.Writer, env func(string) string) error {
	ctx := context.Background()
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	repo, fb := ResolveRepo(ctx, req, env, dir)
	if fb != nil {
		return errors.New(fb.Reason)
	}
	opts, err := readOptions(req, env)
	if err != nil {
		return err
	}

	c := client.New("")
	var out any
	switch req.Cmd {
	case "view":
		if req.Branch != "" {
			n, err := resolveBranch(ctx, c, repo, req.Branch, opts)
			if err != nil {
				return err
			}
			req.Number = n
		}
		change, err := c.Change(ctx, repo, req.Number, opts)
		if err != nil {
			return err
		}
		if err := servable(change, req.Fields); err != nil {
			return err
		}
		out = Shape(change, req.Fields)
	default:
		changes, err := list(ctx, c, repo, req, opts)
		if err != nil {
			return err
		}
		shaped := make([]map[string]any, 0, len(changes))
		for _, ch := range changes {
			if err := servable(ch, req.Fields); err != nil {
				return err
			}
			shaped = append(shaped, Shape(ch, req.Fields))
		}
		out = shaped
	}

	return emit(stdout, out, req.JQ)
}

// branchNotFound is a branch-name target with no open PR. Run answers it in
// gh's own words instead of falling back.
type branchNotFound struct{ branch string }

func (e *branchNotFound) Error() string {
	return fmt.Sprintf("no pull requests found for branch %q", e.branch)
}

// byBranchCap is the provider's own bound on a by-branch list
// (internal/github/lists.go byBranchSize): the daemon can only ever report
// that many changes for a branch, so a list of that length says "these 100"
// and not "these are all".
const byBranchCap = 100

// resolveBranch turns a branch-name target into the number to serve. The
// highest open number wins: numbers only grow, so that is the most recently
// opened PR on the branch, which is what gh serves; closed and merged ones are
// ignored, so a branch reopened as a new PR is not shadowed by the old one. A
// branch with only closed or merged PRs falls back to gh, which serves them.
// Only a fresh read may answer that the branch has nothing open: the first one
// is served from the daemon's cache, and a PR opened since that fetch is exactly
// the case gh would find.
func resolveBranch(ctx context.Context, c *client.Client, repo forge.RepoRef, branch string, opts client.ReadOptions) (int, error) {
	// A light read: only the numbers matter here, and the change read below
	// fetches whatever fields the request asked for.
	changes, err := c.ByBranch(ctx, repo, branch, client.ReadOptions{MaxAge: opts.MaxAge})
	if err != nil {
		return 0, err
	}
	n, err := openOnBranch(changes, branch)
	if err != nil || n > 0 {
		return n, err
	}
	zero := time.Duration(0)
	fresh, err := c.ByBranch(ctx, repo, branch, client.ReadOptions{MaxAge: &zero})
	if err != nil {
		return 0, err
	}
	n, err = openOnBranch(fresh, branch)
	if err != nil || n > 0 {
		return n, err
	}
	if len(fresh) >= byBranchCap {
		return 0, fmt.Errorf("branch %q: the by-branch list is full at %d changes, which cannot prove there is no open PR", branch, byBranchCap)
	}
	// gh serves the newest PR in any state when none is open; forged does not,
	// so a branch with only closed or merged PRs is gh's to answer.
	if len(fresh) > 0 {
		return 0, fmt.Errorf("branch %q has only closed or merged PRs, which gh serves and forged does not", branch)
	}
	return 0, &branchNotFound{branch: branch}
}

// openOnBranch picks the highest open change on branch, or 0 when the list
// holds none. A change whose head is not branch means the daemon did not apply
// the lookup it was asked for, so the list is not the branch's and nothing read
// off it is trustworthy — least of all an absence.
func openOnBranch(changes []forge.Change, branch string) (int, error) {
	found := 0
	for _, ch := range changes {
		if ch.Head.Ref != branch {
			return 0, fmt.Errorf("daemon listed %s#%d from branch %q for %q", ch.Repo, ch.Number, ch.Head.Ref, branch)
		}
		if ch.IsOpen() && ch.Number > found {
			found = ch.Number
		}
	}
	return found, nil
}

func list(ctx context.Context, c *client.Client, repo forge.RepoRef, req Request, opts client.ReadOptions) ([]forge.Change, error) {
	q := client.ListQuery{Head: req.Head, Author: req.Author, State: req.State}
	// The daemon rejects limits above maxHeadLimit; SelectList applies the
	// requested limit either way.
	if req.Limit <= maxHeadLimit {
		q.Limit = req.Limit
	}
	changes, err := c.List(ctx, repo, q, opts)
	if err != nil {
		return nil, err
	}
	return SelectList(changes, req.State, req.Limit), nil
}

// addedFields are the fields that need data older daemons and snapshots lack.
var addedFields = []string{
	"createdAt", "baseRefOid", "mergeCommit", "closingIssuesReferences", "checkRuns",
	"comments", "reviews", "reviewThreads", "latestReviews",
}

// servable reports why c cannot answer fields exactly. GitHub always sets
// createdAt, so a zero one marks a change cached before the added fields
// existed, whose values for them would read as empty rather than unknown.
func servable(c forge.Change, fields []string) error {
	has := func(f string) bool { return slices.Contains(fields, f) }
	conv := conversation(c)
	switch {
	case c.CreatedAt.IsZero() && slices.ContainsFunc(fields, func(f string) bool { return slices.Contains(addedFields, f) }):
		return errors.New("daemon data predates the requested fields; restart forged")
	case (has("statusCheckRollup") || has("checkRuns")) && c.Checks.Omitted:
		return errors.New("checks were not fetched")
	case has("statusCheckRollup") && c.Checks.Truncated:
		return errors.New("check rollup is truncated")
	case has("checkRuns") && c.Checks.Truncated:
		return errors.New("check runs are truncated")
	case has("closingIssuesReferences") && c.ClosingIssuesTruncated:
		return errors.New("closing issues are truncated")
	case has("latestReviews") && c.ReviewsTruncated:
		return errors.New("latest reviews are truncated")
	case (has("comments") || has("reviews") || has("reviewThreads")) && c.Conversation == nil:
		return errors.New("conversation is missing")
	case has("commits") && c.Commits == nil:
		return errors.New("commits were not fetched")
	case has("reviewThreads") && conv.ThreadsTruncated:
		return errors.New("review threads are truncated")
	case has("comments") && conv.CommentsTruncated:
		return errors.New("comments are truncated")
	case has("reviews") && conv.ReviewsTruncated:
		return errors.New("reviews are truncated")
	}
	return nil
}

func firstForgedOnly(fields []string) string {
	for _, f := range fields {
		if forgedOnlyFields[f] {
			return f
		}
	}
	return ""
}

func readOptions(req Request, env func(string) string) (client.ReadOptions, error) {
	o := client.ReadOptions{
		Conversation: slices.ContainsFunc(req.Fields, func(f string) bool {
			return f == "comments" || f == "reviews" || f == "reviewThreads"
		}),
		Checks: slices.ContainsFunc(req.Fields, func(f string) bool {
			return f == "statusCheckRollup" || f == "checkRuns"
		}),
		Commits: slices.Contains(req.Fields, "commits"),
	}
	if err := applyMaxAge(&o, req.MaxAge, env); err != nil {
		return client.ReadOptions{}, err
	}
	return o, nil
}

// applyMaxAge sets o.MaxAge from the --max-age value, else FORGED_MAX_AGE. It
// stays nil when neither is set, which means the daemon's default freshness.
func applyMaxAge(o *client.ReadOptions, flag *time.Duration, env func(string) string) error {
	if flag != nil {
		o.MaxAge = flag
		return nil
	}
	v := env("FORGED_MAX_AGE")
	if v == "" {
		return nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fmt.Errorf("invalid FORGED_MAX_AGE %q", v)
	}
	o.MaxAge = &d
	return nil
}

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	if err != nil {
		return false
	}
	return st.Mode()&os.ModeCharDevice != 0
}

func fallback(args []string, stderr io.Writer, env func(string) string, cause error) int {
	if env("FORGED_NO_FALLBACK") == "1" {
		_, _ = fmt.Fprintf(stderr, "forged: %v\n", cause)
		return 1
	}
	path, err := exec.LookPath("gh")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "forged: %v; gh not found for fallback: %v\n", cause, err)
		return 1
	}
	err = syscall.Exec(path, append([]string{"gh"}, withoutMaxAge(args)...), os.Environ()) //nolint:gosec // G204: fixed gh invocation
	_, _ = fmt.Fprintf(stderr, "forged: exec gh: %v\n", err)
	return 1
}

// withoutMaxAge drops forged's own --max-age flag, which gh rejects.
func withoutMaxAge(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "--max-age":
			i++
		case strings.HasPrefix(args[i], "--max-age="):
		default:
			out = append(out, args[i])
		}
	}
	return out
}
