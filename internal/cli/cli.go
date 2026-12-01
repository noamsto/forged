// Package cli dispatches the forged subcommands.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/noamsto/forged/client"
	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/ghcompat"
)

var version = "dev"

var errStaleDaemon = errors.New("daemon is older than this client; restart it")

const usage = `usage: forged <command>

commands:
  serve [--socket PATH] [--snapshot PATH] [--lease-ttl D] [--hot-interval D] [--warm-interval D]
  pr view|list ...                gh-compatible, served from the daemon
  run list|view ...               gh-compatible, served from the daemon
  job view ID --json FIELDS       one workflow job, served from the daemon
  checks REF --json FIELDS        commit checks behind a ref, served from the daemon
  invalidate [host/]owner/repo[#N|@REF]  refetch a repo's open list, one change or a ref's checks and runs now
  watch [-R owner/repo] [--pr N | --ref REF | --run ID] [--event t1,t2] [--since SEQ]
                                  print change events as JSON lines until interrupted
  hooks [--config PATH]           run local commands on forge events (subscriber process)
  status                          print daemon version and stats as JSON
  version
  help
`

// Main runs the subcommand named by args[0] and returns the process exit code.
func Main(args []string) int {
	return run(args, os.Stdout, os.Stderr)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		_, _ = fmt.Fprintln(stdout, "forged "+version)
		return 0
	case "help":
		_, _ = fmt.Fprint(stdout, usage)
		return 0
	case "serve":
		return serve(args[1:], stderr)
	case "pr":
		return ghcompat.Run(args, stdout, stderr, os.Getenv)
	case "run":
		return ghcompat.RunCmd(args, stdout, stderr, os.Getenv)
	case "job":
		return ghcompat.JobCmd(args, stdout, stderr, os.Getenv)
	case "checks":
		return ghcompat.ChecksCmd(args, stdout, stderr, os.Getenv)
	case "invalidate":
		return invalidate(args[1:], stderr)
	case "watch":
		return watch(args[1:], stdout, stderr)
	case "hooks":
		return hooksCmd(args[1:], stderr)
	case "status":
		return status(stdout, stderr)
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
}

func invalidate(args []string, stderr io.Writer) int {
	if len(args) != 1 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	keys, err := parseKeys(args[0])
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "forged: %v\n%s", err, usage)
		return 2
	}
	c := client.New("")
	for _, k := range keys {
		if err := c.Invalidate(context.Background(), k); err != nil {
			var apiErr *client.APIError
			if errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest && strings.HasPrefix(apiErr.Message, "unknown key kind") {
				err = errStaleDaemon
			}
			_, _ = fmt.Fprintf(stderr, "forged: %v\n", err)
			return 1
		}
	}
	return 0
}

// parseKeys reads "[host/]owner/repo" as the repo's open list,
// "[host/]owner/repo#N" as one change and "[host/]owner/repo@REF" as the ref's
// checks plus, for a branch, its workflow runs.
func parseKeys(s string) ([]forge.Key, error) {
	i := strings.IndexAny(s, "#@")
	if i < 0 {
		i = len(s)
	}
	repo, err := forge.ParseRepo(s[:i])
	if err != nil {
		return nil, err
	}
	if i == len(s) {
		return []forge.Key{forge.RepoOpen(repo)}, nil
	}
	rest := s[i+1:]
	if s[i] == '@' {
		branch := forge.NormalizeRef(rest)
		if branch == "" {
			return nil, fmt.Errorf("empty ref in %q", s)
		}
		keys := []forge.Key{forge.RefChecksKey(repo, rest)}
		if forge.IsBranchName(branch) {
			keys = append(keys, forge.RunsKey(repo, branch))
		}
		return keys, nil
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 1 {
		return nil, fmt.Errorf("invalid change number %q", rest)
	}
	return []forge.Key{forge.ChangeKey(repo, n)}, nil
}

func status(stdout, stderr io.Writer) int {
	s, err := client.New("").Status(context.Background())
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "forged: %v\n", err)
		return 1
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(s); err != nil {
		_, _ = fmt.Fprintf(stderr, "forged: %v\n", err)
		return 1
	}
	return 0
}
