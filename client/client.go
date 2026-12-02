// Package client talks to the forged daemon over its unix socket.
//
//	cl := client.New("") // DefaultSocket()
//	maxAge := time.Minute
//	c, err := cl.Change(ctx, forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}, 7,
//		client.ReadOptions{MaxAge: &maxAge})
//	if errors.Is(err, client.ErrUnavailable) {
//		// daemon not running: fall back to the forge directly
//	}
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/noamsto/forged/forge"
)

const callTimeout = 15 * time.Second

var (
	// ErrUnavailable means the daemon could not be reached or did not answer in time.
	ErrUnavailable = errors.New("forged daemon unavailable")
	// ErrNotFound means the daemon answered 404 for the requested change.
	ErrNotFound = errors.New("not found")
	// ErrStaleDaemon means the daemon answered without honouring a parameter
	// this client relies on (author, include), so it predates the client.
	ErrStaleDaemon = errors.New("forged daemon is older than this client")

	// errNoRoute marks a 404 without the JSON error body every forged route
	// writes: the daemon has no such route.
	errNoRoute = errors.New("no such route")
)

// APIError is a non-2xx daemon response other than 404.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("forged: %d: %s", e.Status, e.Message) }

// ReadOptions tunes freshness. A nil MaxAge uses the daemon default.
type ReadOptions struct {
	MaxAge *time.Duration
	Focus  bool
	// Conversation attaches review threads, comments and reviews to each change
	// returned by Change and List; the other reads ignore it.
	Conversation bool
	// Checks fetches check data (include=checks); without it changes nobody
	// asked checks for carry checks.omitted.
	Checks bool
	// Commits attaches the change's commits, oldest first, as gh's --json
	// commits reports them (include=commits); Change and List honour it, the
	// other reads ignore it. Change fails with ErrStaleDaemon when the reply
	// carries none, which is what a daemon predating the include leaves out.
	Commits bool
}

// Status is the daemon's build version and cache statistics.
type Status struct {
	Version string          `json:"version"`
	Stats   json.RawMessage `json:"stats"`
}

type Client struct {
	hc *http.Client
}

// DefaultSocket returns $FORGED_SOCKET, else $XDG_RUNTIME_DIR/forged/forged.sock,
// or "" when neither is set.
func DefaultSocket() string {
	if s := os.Getenv("FORGED_SOCKET"); s != "" {
		return s
	}
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "forged", "forged.sock")
}

// New returns a client for the daemon at socket; empty means DefaultSocket().
func New(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket()
	}
	return &Client{hc: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if socket == "" {
				return nil, errors.New("neither FORGED_SOCKET nor XDG_RUNTIME_DIR is set")
			}
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

const base = "http://forged"

func (o ReadOptions) apply(q url.Values) {
	if o.MaxAge != nil {
		q.Set("max_age", o.MaxAge.String())
	}
	if o.Focus {
		q.Set("focus", "1")
	}
}

func (o ReadOptions) applyInclude(q url.Values) {
	var parts []string
	if o.Conversation {
		parts = append(parts, "conversation")
	}
	if o.Checks {
		parts = append(parts, "checks")
	}
	if o.Commits {
		parts = append(parts, "commits")
	}
	if len(parts) > 0 {
		q.Set("include", strings.Join(parts, ","))
	}
}

type changesResponse struct {
	Changes []forge.Change `json:"changes"`
	Author  string         `json:"author"`
}

func (c *Client) Change(ctx context.Context, repo forge.RepoRef, n int, o ReadOptions) (forge.Change, error) {
	q := url.Values{"repo": {repo.String()}, "number": {strconv.Itoa(n)}}
	o.apply(q)
	o.applyInclude(q)
	var r changesResponse
	if err := c.do(ctx, http.MethodGet, "/v1/change", q, nil, &r); err != nil {
		return forge.Change{}, err
	}
	if len(r.Changes) == 0 {
		return forge.Change{}, ErrNotFound
	}
	if o.Conversation && r.Changes[0].Conversation == nil {
		return forge.Change{}, ErrStaleDaemon
	}
	if o.Commits && r.Changes[0].Commits == nil {
		return forge.Change{}, ErrStaleDaemon
	}
	return r.Changes[0], nil
}

func (c *Client) ListOpen(ctx context.Context, repo forge.RepoRef, o ReadOptions) ([]forge.Change, error) {
	return c.list(ctx, "/v1/changes", url.Values{"repo": {repo.String()}, "state": {"open"}}, o)
}

// ByBranch returns the changes of repo whose head is branch, in any state.
func (c *Client) ByBranch(ctx context.Context, repo forge.RepoRef, branch string, o ReadOptions) ([]forge.Change, error) {
	return c.list(ctx, "/v1/changes", url.Values{"repo": {repo.String()}, "head": {branch}}, o)
}

// ListQuery selects changes of a repo. An empty Head lists open changes and
// accepts only State "open"; with a Head an empty State means every state.
// Limit 0 means no limit.
type ListQuery struct {
	Head   string
	Author string // a login or "@me"
	State  string // open, closed, merged or all
	Limit  int
}

// List returns the changes of repo matching q, newest first when State or
// Limit is set. The result is checked against q here, so a daemon that
// ignored a parameter cannot yield wrong data: State and Limit are applied
// again, and an ignored Author or Conversation fails with ErrStaleDaemon. An
// invalid State, or one other than open without a Head, is rejected before the
// request, since a daemon that ignores state would answer it with an empty list.
func (c *Client) List(ctx context.Context, repo forge.RepoRef, q ListQuery, o ReadOptions) ([]forge.Change, error) {
	switch q.State {
	case "", "open":
	case "closed", "merged", "all":
		if q.Head == "" {
			return nil, fmt.Errorf("client: state %q needs Head", q.State)
		}
	default:
		return nil, fmt.Errorf("client: invalid state %q", q.State)
	}
	v := url.Values{"repo": {repo.String()}}
	if q.Head != "" {
		v.Set("head", q.Head)
	}
	switch {
	case q.State != "":
		v.Set("state", q.State)
	case q.Head == "":
		v.Set("state", "open")
	}
	if q.Author != "" {
		v.Set("author", q.Author)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	o.apply(v)
	o.applyInclude(v)
	var r changesResponse
	if err := c.do(ctx, http.MethodGet, "/v1/changes", v, nil, &r); err != nil {
		return nil, err
	}
	if q.Author != "" {
		login := q.Author
		if login == "@me" {
			login = r.Author
		}
		if r.Author == "" || !strings.EqualFold(r.Author, login) {
			return nil, ErrStaleDaemon
		}
		for _, ch := range r.Changes {
			if !strings.EqualFold(ch.Author.Login, login) {
				return nil, ErrStaleDaemon
			}
		}
	}
	if o.Conversation {
		for _, ch := range r.Changes {
			if ch.Conversation == nil {
				return nil, ErrStaleDaemon
			}
		}
	}
	state := q.State
	switch {
	case state != "":
	case q.Head == "":
		state = "open"
	case q.Limit > 0:
		state = "all"
	default:
		return r.Changes, nil
	}
	limit := q.Limit
	if limit <= 0 {
		limit = math.MaxInt
	}
	return forge.SelectChanges(r.Changes, state, limit), nil
}

// Search runs a forge search query; a limit of 0 uses the daemon default.
func (c *Client) Search(ctx context.Context, forgeName, q string, limit int, o ReadOptions) ([]forge.Change, error) {
	v := url.Values{"forge": {forgeName}, "q": {q}}
	if limit > 0 {
		v.Set("limit", strconv.Itoa(limit))
	}
	return c.list(ctx, "/v1/search", v, o)
}

func (c *Client) list(ctx context.Context, path string, q url.Values, o ReadOptions) ([]forge.Change, error) {
	o.apply(q)
	// Deliberately only checks: ListOpen, ByBranch and Search are the routes
	// whose callers never ask for a conversation or commits, and each of those
	// costs the daemon a fetch per change (List asks for them itself).
	ReadOptions{Checks: o.Checks}.applyInclude(q)
	var r changesResponse
	if err := c.do(ctx, http.MethodGet, path, q, nil, &r); err != nil {
		return nil, err
	}
	return r.Changes, nil
}

// RunQuery selects runs. The zero value asks for the repo's newest runs.
type RunQuery struct {
	Branch string
	Limit  int
}

// RefChecks reads the commit checks behind ref. A daemon that predates the
// route fails with ErrStaleDaemon.
func (c *Client) RefChecks(ctx context.Context, repo forge.RepoRef, ref string, o ReadOptions) (forge.RefChecks, time.Time, error) {
	var r struct {
		forge.RefChecks
		FetchedAt time.Time `json:"fetchedAt"`
	}
	if err := c.getActions(ctx, "/v1/ref-checks", url.Values{"repo": {repo.String()}, "ref": {ref}}, o, &r); err != nil {
		return forge.RefChecks{}, time.Time{}, err
	}
	r.Repo = repo
	return r.RefChecks, r.FetchedAt, nil
}

// Runs lists workflow runs, newest first. A daemon that predates the route
// fails with ErrStaleDaemon.
func (c *Client) Runs(ctx context.Context, repo forge.RepoRef, q RunQuery, o ReadOptions) (forge.RunList, time.Time, error) {
	v := url.Values{"repo": {repo.String()}}
	if q.Branch != "" {
		v.Set("branch", q.Branch)
	}
	if q.Limit > 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	var r struct {
		forge.RunList
		FetchedAt time.Time `json:"fetchedAt"`
	}
	if err := c.getActions(ctx, "/v1/runs", v, o, &r); err != nil {
		return forge.RunList{}, time.Time{}, err
	}
	return r.RunList, r.FetchedAt, nil
}

// Run reads one workflow run. A daemon that predates the route fails with
// ErrStaleDaemon.
func (c *Client) Run(ctx context.Context, repo forge.RepoRef, id int64, o ReadOptions) (forge.Run, time.Time, error) {
	var r struct {
		Run       forge.Run `json:"run"`
		FetchedAt time.Time `json:"fetchedAt"`
	}
	if err := c.getActions(ctx, "/v1/run", url.Values{"repo": {repo.String()}, "id": {strconv.FormatInt(id, 10)}}, o, &r); err != nil {
		return forge.Run{}, time.Time{}, err
	}
	return r.Run, r.FetchedAt, nil
}

// Job reads one workflow job. A daemon that predates the route fails with
// ErrStaleDaemon.
func (c *Client) Job(ctx context.Context, repo forge.RepoRef, id int64, o ReadOptions) (forge.Job, time.Time, error) {
	var r struct {
		Job       forge.Job `json:"job"`
		FetchedAt time.Time `json:"fetchedAt"`
	}
	if err := c.getActions(ctx, "/v1/job", url.Values{"repo": {repo.String()}, "id": {strconv.FormatInt(id, 10)}}, o, &r); err != nil {
		return forge.Job{}, time.Time{}, err
	}
	return r.Job, r.FetchedAt, nil
}

func (c *Client) getActions(ctx context.Context, path string, q url.Values, o ReadOptions, out any) error {
	o.apply(q)
	err := c.do(ctx, http.MethodGet, path, q, nil, out)
	if errors.Is(err, errNoRoute) {
		return ErrStaleDaemon
	}
	return err
}

func (c *Client) Invalidate(ctx context.Context, k forge.Key) error {
	body, err := json.Marshal(map[string]forge.Key{"key": k})
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/v1/invalidate", nil, body, nil)
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	err := c.do(ctx, http.MethodGet, "/v1/status", nil, nil, &s)
	return s, err
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	respBody, err := c.send(ctx, method, path, q, body)
	if err != nil {
		return err
	}
	defer func() { _ = respBody.Close() }()
	if out == nil {
		_, err = io.Copy(io.Discard, respBody)
		return err
	}
	if err := json.NewDecoder(respBody).Decode(out); err != nil {
		return fmt.Errorf("decode %s response: %w", path, err)
	}
	return nil
}

// send issues the request and maps transport failures and non-2xx statuses to typed errors.
func (c *Client) send(ctx context.Context, method, path string, q url.Values, body []byte) (io.ReadCloser, error) {
	resp, err := c.sendResp(ctx, method, path, q, body)
	if err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// sendResp is send returning the whole 2xx response so callers can read its headers.
func (c *Client) sendResp(ctx context.Context, method, path string, q url.Values, body []byte) (*http.Response, error) {
	u := base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer func() { _ = resp.Body.Close() }()
	var e struct {
		Error string `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&e)
	if resp.StatusCode == http.StatusNotFound {
		if e.Error == "" {
			return nil, fmt.Errorf("%w: %w", ErrNotFound, errNoRoute)
		}
		return nil, ErrNotFound
	}
	return nil, &APIError{Status: resp.StatusCode, Message: e.Error}
}
