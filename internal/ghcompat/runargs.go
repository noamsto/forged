package ghcompat

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	defaultRunLimit = 20
	maxRunLimit     = 100
)

// RunRequest is a parsed `forged run list|view`, `job view` or `checks`
// invocation.
type RunRequest struct {
	Cmd      string // "run-list", "run-view", "job-view" or "checks"
	Repo     string
	Branch   string
	Workflow string
	Status   string
	Event    string
	User     string
	Ref      string
	ID       int64
	Limit    int
	Fields   []string
	JQ       string
	MaxAge   *time.Duration
}

var (
	runLongFlags = map[string]string{
		"repo": "repo", "branch": "branch", "limit": "limit", "workflow": "workflow", "status": "status",
		"event": "event", "user": "user", "json": "json", "jq": "jq", "max-age": "max-age",
	}
	runShortFlags = map[string]string{
		"R": "repo", "b": "branch", "L": "limit", "w": "workflow", "s": "status", "e": "event", "u": "user", "q": "jq",
	}
	runListOnlyFlags = []string{"branch", "limit", "workflow", "status", "event", "user"}

	readLongFlags  = map[string]string{"repo": "repo", "json": "json", "jq": "jq", "max-age": "max-age"}
	readShortFlags = map[string]string{"R": "repo", "q": "jq"}
)

// ParseRun maps `gh run list|view` argv (after the program name) onto a
// RunRequest, or reports why the real gh has to handle it.
func ParseRun(args []string) (RunRequest, *Fallback) {
	if len(args) < 2 || args[0] != "run" || (args[1] != "list" && args[1] != "view") {
		return RunRequest{}, fallbackf("not run list/view")
	}
	req := RunRequest{Cmd: "run-" + args[1]}
	flags, positional, fb := splitArgs(args[2:], runLongFlags, runShortFlags)
	if fb != nil {
		return RunRequest{}, fb
	}
	if req.Cmd == "run-view" {
		for _, name := range runListOnlyFlags {
			if _, ok := flags[name]; ok {
				return RunRequest{}, fallbackf("--%s is not supported by run view", name)
			}
		}
	}
	if err := parseReadFlags(&req, flags, hasKey(runFields)); err != nil {
		return RunRequest{}, fallbackf("%v", err)
	}

	if req.Cmd == "run-view" {
		id, err := parseID(positional, "run view")
		if err != nil {
			return RunRequest{}, fallbackf("%v", err)
		}
		req.ID = id
		return req, nil
	}
	if len(positional) > 0 {
		return RunRequest{}, fallbackf("unexpected argument %q", positional[0])
	}
	req.Branch, req.Workflow, req.Status = flags["branch"], flags["workflow"], flags["status"]
	req.Event, req.User = flags["event"], flags["user"]
	req.Limit = defaultRunLimit
	if l, ok := flags["limit"]; ok {
		n, err := strconv.Atoi(l)
		if err != nil || n <= 0 {
			return RunRequest{}, fallbackf("invalid --limit %q", l)
		}
		if n > maxRunLimit {
			return RunRequest{}, fallbackf("--limit above %d", maxRunLimit)
		}
		req.Limit = n
	}
	return req, nil
}

// ParseJob maps `forged job view <id>` argv onto a RunRequest; it has no gh
// equivalent to fall back to.
func ParseJob(args []string) (RunRequest, error) {
	if len(args) < 2 || args[0] != "job" || args[1] != "view" {
		return RunRequest{}, errors.New("usage: forged job view <id> --json FIELDS")
	}
	req := RunRequest{Cmd: "job-view"}
	flags, positional, fb := splitArgs(args[2:], readLongFlags, readShortFlags)
	if fb != nil {
		return RunRequest{}, errors.New(fb.Reason)
	}
	if err := parseReadFlags(&req, flags, hasKey(jobFields)); err != nil {
		return RunRequest{}, err
	}
	id, err := parseID(positional, "job view")
	if err != nil {
		return RunRequest{}, err
	}
	req.ID = id
	return req, nil
}

// ParseChecks maps `forged checks <ref>` argv onto a RunRequest; it has no gh
// equivalent to fall back to.
func ParseChecks(args []string) (RunRequest, error) {
	if len(args) < 1 || args[0] != "checks" {
		return RunRequest{}, errors.New("usage: forged checks <ref> --json FIELDS")
	}
	req := RunRequest{Cmd: "checks"}
	flags, positional, fb := splitArgs(args[1:], readLongFlags, readShortFlags)
	if fb != nil {
		return RunRequest{}, errors.New(fb.Reason)
	}
	if err := parseReadFlags(&req, flags, hasKey(checksFields)); err != nil {
		return RunRequest{}, err
	}
	if len(positional) != 1 {
		return RunRequest{}, errors.New("checks needs exactly one ref")
	}
	req.Ref = positional[0]
	return req, nil
}

// parseReadFlags fills the flags shared by every read command and validates
// --json against the command's field names.
func parseReadFlags(req *RunRequest, flags map[string]string, valid func(string) bool) error {
	req.Repo = flags["repo"]
	req.JQ = flags["jq"]
	if v, ok := flags["max-age"]; ok {
		d, err := time.ParseDuration(v)
		if err != nil {
			return fmt.Errorf("invalid --max-age %q", v)
		}
		req.MaxAge = &d
	}
	if flags["json"] == "" {
		return errors.New("--json with fields is required")
	}
	req.Fields = strings.Split(flags["json"], ",")
	for _, f := range req.Fields {
		if !valid(f) {
			return fmt.Errorf("unsupported field %q", f)
		}
	}
	return nil
}

func parseID(positional []string, cmd string) (int64, error) {
	if len(positional) != 1 {
		return 0, fmt.Errorf("%s needs exactly one id", cmd)
	}
	id, err := strconv.ParseInt(positional[0], 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s id %q", cmd, positional[0])
	}
	return id, nil
}

func hasKey[V any](m map[string]V) func(string) bool {
	return func(k string) bool { _, ok := m[k]; return ok }
}
