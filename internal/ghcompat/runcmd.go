package ghcompat

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strconv"

	"github.com/noamsto/forged/client"
	"github.com/noamsto/forged/forge"
)

// RunCmd serves a `gh run view|list` invocation from the daemon and returns
// the exit code. Anything it cannot answer exactly is exec'd to the real gh.
func RunCmd(args []string, stdout, stderr io.Writer, env func(string) string) int {
	req, fb := ParseRun(args)
	if fb != nil {
		return fallback(args, stderr, env, errors.New(fb.Reason))
	}
	if err := serveRun(req, stdout, env); err != nil {
		return fallback(args, stderr, env, err)
	}
	return 0
}

// JobCmd serves `forged job view`. gh has no equivalent, so errors are final.
func JobCmd(args []string, stdout, stderr io.Writer, env func(string) string) int {
	req, err := ParseJob(args)
	return serveNoFallback(req, err, stdout, stderr, env)
}

// ChecksCmd serves `forged checks <ref>`. gh has no equivalent, so errors are final.
func ChecksCmd(args []string, stdout, stderr io.Writer, env func(string) string) int {
	req, err := ParseChecks(args)
	if err == nil && forge.NormalizeRef(req.Ref) == "" {
		err = fmt.Errorf("invalid ref %q", req.Ref)
	}
	return serveNoFallback(req, err, stdout, stderr, env)
}

func serveNoFallback(req RunRequest, parseErr error, stdout, stderr io.Writer, env func(string) string) int {
	if parseErr != nil {
		_, _ = fmt.Fprintf(stderr, "forged: %v\n", parseErr)
		return 2
	}
	err := serveRun(req, stdout, env)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, client.ErrNotFound):
		_, _ = fmt.Fprintln(stderr, "forged: not found")
	default:
		_, _ = fmt.Fprintf(stderr, "forged: %v\n", err)
	}
	return 1
}

func serveRun(req RunRequest, stdout io.Writer, env func(string) string) error {
	ctx := context.Background()
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	repo, fb := ResolveRepo(ctx, Request{Repo: req.Repo}, env, dir)
	if fb != nil {
		return errors.New(fb.Reason)
	}
	var opts client.ReadOptions
	if err := applyMaxAge(&opts, req.MaxAge, env); err != nil {
		return err
	}
	c := client.New("")

	var out any
	switch req.Cmd {
	case "run-list":
		runs, err := listRuns(ctx, c, repo, req, opts)
		if err != nil {
			return err
		}
		out = ShapeRuns(runs, req.Fields)
	case "run-view":
		run, _, err := c.Run(ctx, repo, req.ID, opts)
		if err != nil {
			return err
		}
		out = ShapeRun(run, req.Fields)
	case "job-view":
		job, _, err := c.Job(ctx, repo, req.ID, opts)
		if err != nil {
			return err
		}
		out = ShapeJob(job, req.Fields)
	default:
		rc, _, err := c.RefChecks(ctx, repo, req.Ref, opts)
		if err != nil {
			return err
		}
		if err := servableChecks(rc, req.Fields); err != nil {
			return err
		}
		out = ShapeChecks(rc, req.Fields)
	}
	return emit(stdout, out, req.JQ)
}

// listRuns applies the filters the daemon cannot. With one set it reads the
// daemon's whole window (the default limit) and trims after filtering, and a
// window the forge truncated that yields too few matches may be missing some.
func listRuns(ctx context.Context, c *client.Client, repo forge.RepoRef, req RunRequest, opts client.ReadOptions) ([]forge.Run, error) {
	post := req.Workflow != "" || req.Status != "" || req.Event != "" || req.User != ""
	q := client.RunQuery{Branch: req.Branch}
	if !post {
		q.Limit = req.Limit
	}
	list, _, err := c.Runs(ctx, repo, q, opts)
	if err != nil {
		return nil, err
	}
	runs := list.Runs
	if post {
		runs = make([]forge.Run, 0, len(list.Runs))
		for _, r := range list.Runs {
			if runMatches(r, req) {
				runs = append(runs, r)
			}
		}
	}
	if len(runs) > req.Limit {
		runs = runs[:req.Limit]
	}
	if post && list.Truncated && len(runs) < req.Limit {
		return nil, errors.New("result may be incomplete")
	}
	return runs, nil
}

func runMatches(r forge.Run, req RunRequest) bool {
	if w := req.Workflow; w != "" && w != r.Name && w != path.Base(r.WorkflowPath) && w != strconv.FormatInt(r.WorkflowID, 10) {
		return false
	}
	if s := req.Status; s != "" && s != r.Status && s != r.Conclusion {
		return false
	}
	return (req.Event == "" || req.Event == r.Event) && (req.User == "" || req.User == r.Actor)
}

// emit renders out as jq output or JSON. Buffered so a mid-stream jq error
// leaves stdout empty before gh reruns.
func emit(stdout io.Writer, out any, jq string) error {
	var buf bytes.Buffer
	var err error
	if jq != "" {
		err = ApplyJQ(&buf, out, jq)
	} else {
		err = Encode(&buf, out, isTTY(stdout))
	}
	if err != nil {
		return err
	}
	_, err = stdout.Write(buf.Bytes())
	return err
}
