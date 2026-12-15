package server_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/client"
	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/cache"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
	"github.com/noamsto/forged/internal/server"
)

var repo = forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}

type harness struct {
	sock  string
	cl    *client.Client
	fake  *forgetest.Fake
	clk   *clock.Fake
	cache *cache.Cache
}

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func setup(t *testing.T) *harness {
	t.Helper()
	return setupWith(t, func(*cache.Options) {})
}

func setupWith(t *testing.T, tune func(*cache.Options)) *harness {
	t.Helper()
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	fake := forgetest.New()
	o := cache.DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	tune(&o)
	c := cache.New(map[string]forge.Provider{"github/github.com": fake}, o)

	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: server.New(c, "v-test")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return &harness{sock: sock, cl: client.New(sock), fake: fake, clk: clk, cache: c}
}

func change(n int, branch string) forge.Change {
	c := forge.Change{
		Repo:   repo,
		Number: n,
		Title:  "change",
		State:  forge.StateOpen,
		Checks: forge.Checks{Rollup: forge.RollupPass},
	}
	c.Head.Ref = branch
	return c
}

func rawGet(t *testing.T, sock, path string) int {
	t.Helper()
	code, _ := rawGetBody(t, sock, path)
	return code
}

func rawGetBody(t *testing.T, sock, path string) (int, []byte) {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := hc.Get("http://forged" + path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, body
}

func rawPost(t *testing.T, sock, path, body string) int {
	t.Helper()
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := hc.Post("http://forged"+path, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode
}

func TestRoutesReturnFakeData(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.fake.SetChanges(repo, []forge.Change{change(1, "feat-a"), change(2, "feat-b")})
	h.fake.SetSearch("is:open", []forge.Change{change(2, "feat-b")})

	got, err := h.cl.Change(ctx, repo, 2, client.ReadOptions{})
	if err != nil || got.Number != 2 {
		t.Fatalf("Change = %+v, %v", got, err)
	}
	open, err := h.cl.ListOpen(ctx, repo, client.ReadOptions{})
	if err != nil || len(open) != 2 {
		t.Fatalf("ListOpen = %d changes, %v", len(open), err)
	}
	br, err := h.cl.ByBranch(ctx, repo, "feat-a", client.ReadOptions{})
	if err != nil || len(br) != 1 || br[0].Number != 1 {
		t.Fatalf("ByBranch = %+v, %v", br, err)
	}
	found, err := h.cl.Search(ctx, "github", "is:open", 10, client.ReadOptions{})
	if err != nil || len(found) != 1 || found[0].Number != 2 {
		t.Fatalf("Search = %+v, %v", found, err)
	}
}

func TestByBranchEmptyIsNotAnError(t *testing.T) {
	h := setup(t)
	got, err := h.cl.ByBranch(context.Background(), repo, "nope", client.ReadOptions{})
	if err != nil || len(got) != 0 {
		t.Fatalf("ByBranch = %+v, %v", got, err)
	}
}

func TestMaxAgeParam(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.fake.SetChanges(repo, []forge.Change{change(1, "b")})
	zero, tenMin := time.Duration(0), 10*time.Minute

	if _, err := h.cl.Change(ctx, repo, 1, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	if n := h.fake.Calls("GetMany"); n != 1 {
		t.Fatalf("calls after first read = %d, want 1", n)
	}
	if _, err := h.cl.Change(ctx, repo, 1, client.ReadOptions{MaxAge: &tenMin}); err != nil {
		t.Fatal(err)
	}
	if n := h.fake.Calls("GetMany"); n != 1 {
		t.Fatalf("calls with max_age=10m = %d, want 1 (memory)", n)
	}
	if _, err := h.cl.Change(ctx, repo, 1, client.ReadOptions{MaxAge: &zero}); err != nil {
		t.Fatal(err)
	}
	if n := h.fake.Calls("GetMany"); n != 2 {
		t.Fatalf("calls with max_age=0 = %d, want 2", n)
	}
}

func TestFocusReachesReadOpts(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.fake.SetChanges(repo, []forge.Change{change(1, "b")})

	if _, err := h.cl.Change(ctx, repo, 1, client.ReadOptions{Focus: true}); err != nil {
		t.Fatal(err)
	}
	// A focused open change is hot: the scheduler refetches it at HotInterval.
	h.clk.Advance(cache.DefaultOptions().HotInterval)
	h.cache.Tick(ctx)
	if n := h.fake.Calls("GetMany"); n != 2 {
		t.Fatalf("GetMany calls = %d, want 2 (focus made it hot)", n)
	}
}

func TestNotFoundMapsToErrNotFound(t *testing.T) {
	h := setup(t)
	_, err := h.cl.Change(context.Background(), repo, 404, client.ReadOptions{})
	if !errors.Is(err, client.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestUpstreamErrorIs502(t *testing.T) {
	h := setup(t)
	h.fake.FailRepo(repo, errors.New("boom"))
	_, err := h.cl.Change(context.Background(), repo, 1, client.ReadOptions{})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadGateway {
		t.Fatalf("err = %v, want APIError 502", err)
	}
}

func TestUnknownHostIs501(t *testing.T) {
	h := setup(t)
	other := forge.RepoRef{Forge: "gitlab", Host: "gitlab.com", Owner: "o", Name: "r"}
	_, err := h.cl.ListOpen(context.Background(), other, client.ReadOptions{})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusNotImplemented {
		t.Fatalf("err = %v, want APIError 501", err)
	}
}

func TestBadParamsAre400(t *testing.T) {
	h := setup(t)
	for _, path := range []string{
		"/v1/change",
		"/v1/change?repo=github.com/o/r",
		"/v1/change?repo=github.com/o/r&number=abc",
		"/v1/change?repo=bad&number=1",
		"/v1/change?repo=github.com/o/r&number=1;2",
		"/v1/changes",
		"/v1/changes?repo=github.com/o/r&max_age=soon",
		"/v1/changes?repo=github.com/o/r&max_age=1%",
		"/v1/search?forge=github",
		"/v1/search?forge=github&q=x&limit=zz",
		"/v1/search?forge=github&q=x%",
		"/v1/watch",
		// A ref that fails to unescape, or carries a bare ";", must not be
		// dropped and read as a whole-repo watch.
		"/v1/watch?repo=github.com/o/r&ref=feat/100%",
		"/v1/watch?repo=github.com/o/r&ref=main;foo",
		"/v1/ref-checks?repo=github.com/o/r",
		"/v1/ref-checks?ref=main",
		"/v1/ref-checks?repo=github.com/o/r&ref=main&max_age=soon",
		"/v1/ref-checks?repo=github.com/o/r&ref=main;x",
		"/v1/runs",
		"/v1/runs?repo=github.com/o/r&limit=0",
		"/v1/runs?repo=github.com/o/r&limit=101",
		"/v1/runs?repo=github.com/o/r&limit=zz",
		"/v1/runs?repo=github.com/o/r&branch=",
		"/v1/runs?repo=github.com/o/r&branch=refs/heads/",
		// A branch that fails to unescape, or that carries a bare ";", must not
		// be dropped and read as an absent branch.
		"/v1/runs?repo=github.com/o/r&branch=feat/100%",
		"/v1/runs?repo=github.com/o/r&branch=main;foo",
		"/v1/run?repo=github.com/o/r",
		"/v1/run?repo=github.com/o/r&id=0",
		"/v1/run?repo=github.com/o/r&id=-3",
		"/v1/run?repo=github.com/o/r&id=abc",
		"/v1/run?repo=github.com/o/r&id=1%",
		"/v1/job?repo=github.com/o/r&id=0",
		"/v1/job?id=1",
		"/v1/job?repo=github.com/o/r&id=1;2",
	} {
		if got := rawGet(t, h.sock, path); got != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400", path, got)
		}
	}
	// The empty-after-normalise rows must name the rejection. The accept side is
	// TestRunsRoute's: a real branch yields its runs, an absent one the repo's.
	for _, path := range []string{
		"/v1/runs?repo=github.com/o/r&branch=",
		"/v1/runs?repo=github.com/o/r&branch=refs/heads/",
	} {
		code, body := rawGetBody(t, h.sock, path)
		if code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400: %s", path, code, body)
			continue
		}
		if !bytes.Contains(body, []byte("invalid branch")) {
			t.Errorf("GET %s body %q, want it to contain %q", path, body, "invalid branch")
		}
	}
}

func TestInvalidateRefetches(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.fake.SetChanges(repo, []forge.Change{change(1, "b")})
	if _, err := h.cl.Change(ctx, repo, 1, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	before := h.fake.Calls("GetMany")

	if err := h.cl.Invalidate(ctx, forge.ChangeKey(repo, 1)); err != nil {
		t.Fatal(err)
	}
	if n := h.fake.Calls("GetMany"); n != before+1 {
		t.Fatalf("GetMany calls = %d, want %d", n, before+1)
	}
}

func TestStatusReportsVersionAndStats(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{change(1, "b")})
	if _, err := h.cl.Change(context.Background(), repo, 1, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	st, err := h.cl.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Version != "v-test" {
		t.Fatalf("version = %q", st.Version)
	}
	var stats cache.Stats
	if err := json.Unmarshal(st.Stats, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Keys != 1 {
		t.Fatalf("stats.Keys = %d, want 1", stats.Keys)
	}
}

// seed is the cursor below every event the cache will emit.
func (h *harness) seed() uint64 { return uint64(h.clk.Now().UnixMicro()) }

// primeChange stores change 1 so later updates produce events.
func (h *harness) primeChange(t *testing.T) forge.Change {
	t.Helper()
	c := change(1, "b")
	h.fake.SetChanges(repo, []forge.Change{c})
	if _, err := h.cl.Change(context.Background(), repo, 1, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	return c
}

// update stores c on the fake and refetches it, emitting the resulting events.
func (h *harness) update(t *testing.T, c forge.Change) {
	t.Helper()
	h.fake.SetChanges(repo, []forge.Change{c})
	if err := h.cl.Invalidate(context.Background(), forge.ChangeKey(repo, c.Number)); err != nil {
		t.Fatal(err)
	}
}

func watchCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func TestWatchStreamsTypedEvents(t *testing.T) {
	h := setup(t)
	c := h.primeChange(t)

	ch, err := h.cl.Subscribe(watchCtx(t), client.SubscribeOptions{Repo: repo, Number: 1})
	if err != nil {
		t.Fatal(err)
	}
	c.Draft = true
	h.update(t, c)
	ev := recv(t, ch)
	if ev.Type != forge.EventDraftChanged || ev.Number != 1 || ev.Repo != repo || ev.New != "draft" || ev.Seq <= h.seed() {
		t.Fatalf("event = %+v", ev)
	}
}

func TestWatchTypesFilter(t *testing.T) {
	h := setup(t)
	c := h.primeChange(t)

	ch, err := h.cl.Subscribe(watchCtx(t), client.SubscribeOptions{
		Repo: repo, Number: 1, Types: []forge.EventType{forge.EventStateChanged, forge.EventHeadChanged},
	})
	if err != nil {
		t.Fatal(err)
	}
	c.Draft = true
	c.State = forge.StateMerged
	h.update(t, c)
	if ev := recv(t, ch); ev.Type != forge.EventStateChanged || ev.New != string(forge.StateMerged) {
		t.Fatalf("first event = %+v, want state.changed", ev)
	}

	c.Draft = false
	c.Head.SHA = "abc"
	h.update(t, c)
	if ev := recv(t, ch); ev.Type != forge.EventHeadChanged {
		t.Fatalf("second event = %+v, want head.changed", ev)
	}
}

func TestWatchSinceReplays(t *testing.T) {
	h := setup(t)
	c := h.primeChange(t)
	c.Draft = true
	h.update(t, c)
	c.State = forge.StateMerged
	h.update(t, c)

	ch, err := h.cl.Subscribe(watchCtx(t), client.SubscribeOptions{Repo: repo, Number: 1, Since: new(h.seed())})
	if err != nil {
		t.Fatal(err)
	}
	first, second := recv(t, ch), recv(t, ch)
	if first.Type != forge.EventDraftChanged || second.Type != forge.EventStateChanged || second.Seq <= first.Seq {
		t.Fatalf("replay = %+v, %+v", first, second)
	}

	ch, err = h.cl.Subscribe(watchCtx(t), client.SubscribeOptions{Repo: repo, Number: 1, Since: new(first.Seq)})
	if err != nil {
		t.Fatal(err)
	}
	if ev := recv(t, ch); ev.Seq != second.Seq {
		t.Fatalf("replay after first = %+v, want seq %d", ev, second.Seq)
	}
}

func TestWatchSinceBelowRingResyncsFirst(t *testing.T) {
	h := setupWith(t, func(o *cache.Options) { o.EventBuffer = 1 })
	c := h.primeChange(t)
	c.Draft = true
	h.update(t, c)
	c.State = forge.StateMerged
	h.update(t, c)

	ch, err := h.cl.Subscribe(watchCtx(t), client.SubscribeOptions{Repo: repo, Number: 1, Since: new(h.seed())})
	if err != nil {
		t.Fatal(err)
	}
	gap, kept := recv(t, ch), recv(t, ch)
	if gap.Type != forge.EventResync || kept.Type != forge.EventStateChanged || gap.Seq != kept.Seq-1 {
		t.Fatalf("stream = %+v, %+v", gap, kept)
	}
}

func TestWatchRejectsBadParams(t *testing.T) {
	h := setup(t)
	for path, want := range map[string]int{
		"/v1/watch?repo=github.com/o/r&types=bogus":                    http.StatusBadRequest,
		"/v1/watch?repo=github.com/o/r&types=state.changed,bogus":      http.StatusBadRequest,
		"/v1/watch?repo=github.com/o/r&types=resync":                   http.StatusBadRequest,
		"/v1/watch?repo=github.com/o/r&since=abc":                      http.StatusBadRequest,
		"/v1/watch?repo=github.com/o/r&since=-1":                       http.StatusBadRequest,
		"/v1/watch?repo=gitlab.com/o/r":                                http.StatusNotImplemented,
		"/v1/watch?repo=gitlab.com/o/r&types=state.changed&since=1234": http.StatusNotImplemented,
	} {
		if got := rawGet(t, h.sock, path); got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
}

func recv(t *testing.T, ch <-chan forge.ChangeEvent) forge.ChangeEvent {
	t.Helper()
	select {
	case ev, ok := <-ch:
		if !ok {
			t.Fatal("watch channel closed")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch event")
	}
	return forge.ChangeEvent{}
}

func TestUnavailableSocket(t *testing.T) {
	cl := client.New(filepath.Join(shortDir(t), "missing.sock"))
	_, err := cl.Status(context.Background())
	if !errors.Is(err, client.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestChangeRejectsOutOfRangeNumber(t *testing.T) {
	h := setup(t)
	for _, n := range []string{"0", "-1", "2147483648"} {
		if got := rawGet(t, h.sock, "/v1/change?repo=github.com/o/r&number="+n); got != http.StatusBadRequest {
			t.Errorf("number=%s = %d, want 400", n, got)
		}
	}
}

func TestInvalidateRejectsInvalidKeys(t *testing.T) {
	h := setup(t)
	const r = `{"forge":"github","host":"github.com","owner":"o","name":"r"}`
	bad := map[string]string{
		"unknown kind":        `{"kind":"nope"}`,
		"empty kind":          `{}`,
		"no owner":            `{"kind":"repo-open","repo":{"forge":"github","host":"github.com","name":"r"}}`,
		"no name":             `{"kind":"repo-open","repo":{"forge":"github","host":"github.com","owner":"o"}}`,
		"change number 0":     `{"kind":"change","repo":` + r + `,"number":0}`,
		"change too big":      `{"kind":"change","repo":` + r + `,"number":2147483648}`,
		"branch empty":        `{"kind":"change-by-branch","repo":` + r + `}`,
		"query empty":         `{"kind":"query","repo":{"forge":"github"},"limit":10}`,
		"query limit 0":       `{"kind":"query","repo":{"forge":"github"},"query":"x","limit":0}`,
		"query limit 101":     `{"kind":"query","repo":{"forge":"github"},"query":"x","limit":101}`,
		"query without forge": `{"kind":"query","query":"x","limit":10}`,
		"ref-checks no ref":   `{"kind":"ref-checks","repo":` + r + `}`,
		"ref-checks no repo":  `{"kind":"ref-checks","ref":"main"}`,
		"run id 0":            `{"kind":"run","repo":` + r + `}`,
		"job id negative":     `{"kind":"job","repo":` + r + `,"id":-1}`,
		"job no name":         `{"kind":"job","repo":{"forge":"github","host":"github.com","owner":"o"},"id":1}`,
	}
	for name, key := range bad {
		if got := rawPost(t, h.sock, "/v1/invalidate", `{"key":`+key+`}`); got != http.StatusBadRequest {
			t.Errorf("%s: POST = %d, want 400", name, got)
		}
	}
}

func TestSearchLimit(t *testing.T) {
	h := setup(t)
	h.fake.SetSearch("is:open", []forge.Change{change(2, "b")})
	for limit, want := range map[string]int{"0": 400, "-1": 400, "101": 400, "100": 200, "1": 200} {
		if got := rawGet(t, h.sock, "/v1/search?forge=github&q=is:open&limit="+limit); got != want {
			t.Errorf("limit=%s = %d, want %d", limit, got, want)
		}
	}
	if got := rawGet(t, h.sock, "/v1/search?forge=github&q=is:open"); got != 200 {
		t.Errorf("absent limit = %d, want 200", got)
	}
}

type limitProvider struct {
	*forgetest.Fake
	limit int
}

func (p *limitProvider) Search(ctx context.Context, q string, limit int) ([]forge.Change, error) {
	p.limit = limit
	return p.Fake.Search(ctx, q, limit)
}

func TestSearchAbsentLimitDefaultsTo30(t *testing.T) {
	p := &limitProvider{Fake: forgetest.New()}
	c := cache.New(map[string]forge.Provider{"github/github.com": p}, cache.DefaultOptions())
	rec := httptest.NewRecorder()
	server.New(c, "v").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/search?forge=github&q=is:open", nil))
	if rec.Code != 200 || p.limit != 30 {
		t.Fatalf("status = %d, provider limit = %d, want 200 and 30", rec.Code, p.limit)
	}
}

type listResponse struct {
	Changes []forge.Change `json:"changes"`
	Author  *string        `json:"author"`
}

func getList(t *testing.T, sock, query string) (int, listResponse) {
	t.Helper()
	code, body := rawGetBody(t, sock, "/v1/changes?repo=github.com/o/r&"+query)
	var r listResponse
	if code == http.StatusOK {
		if err := json.Unmarshal(body, &r); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
	}
	return code, r
}

func numbers(cs []forge.Change) []int {
	out := make([]int, len(cs))
	for i, c := range cs {
		out[i] = c.Number
	}
	return out
}

func authored(n int, branch, login string) forge.Change {
	c := change(n, branch)
	c.Author.Login = login
	return c
}

func TestAuthorFilter(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{
		authored(1, "a", "Alice"), authored(2, "b", "bob"), authored(3, "a", "alice"), authored(4, "a", "bob"),
	})

	code, got := getList(t, h.sock, "author=ALICE")
	if code != http.StatusOK || !slices.Equal(numbers(got.Changes), []int{3, 1}) {
		t.Fatalf("author filter = %d %v", code, numbers(got.Changes))
	}
	if got.Author == nil || *got.Author != "ALICE" {
		t.Fatalf("echo = %v, want the requested login", got.Author)
	}

	code, got = getList(t, h.sock, "author=alice&head=a")
	if code != http.StatusOK || !slices.Equal(numbers(got.Changes), []int{3, 1}) {
		t.Fatalf("author+head = %d %v", code, numbers(got.Changes))
	}
	code, got = getList(t, h.sock, "author=bob&head=a")
	if code != http.StatusOK || !slices.Equal(numbers(got.Changes), []int{4}) {
		t.Fatalf("author=bob+head = %d %v", code, numbers(got.Changes))
	}

	code, got = getList(t, h.sock, "author=nobody")
	if code != http.StatusOK || len(got.Changes) != 0 || got.Author == nil {
		t.Fatalf("no match = %d %v echo %v", code, got.Changes, got.Author)
	}

	_, got = getList(t, h.sock, "")
	if got.Author != nil || len(got.Changes) != 4 {
		t.Fatalf("no author filter: echo %v, %d changes", got.Author, len(got.Changes))
	}
}

func TestAuthorMeUsesViewer(t *testing.T) {
	h := setup(t)
	h.fake.SetViewer("Bob")
	h.fake.SetChanges(repo, []forge.Change{authored(1, "a", "alice"), authored(2, "b", "bob")})

	code, got := getList(t, h.sock, "author=@me")
	if code != http.StatusOK || !slices.Equal(numbers(got.Changes), []int{2}) {
		t.Fatalf("@me = %d %v", code, numbers(got.Changes))
	}
	if got.Author == nil || *got.Author != "Bob" {
		t.Fatalf("echo = %v, want the viewer login", got.Author)
	}
}

func TestAuthorMeWithoutViewerProviderIs501(t *testing.T) {
	fake := forgetest.New()
	fake.SetChanges(repo, []forge.Change{authored(1, "a", "alice")})
	c := cache.New(map[string]forge.Provider{"github/github.com": struct{ forge.Provider }{fake}}, cache.DefaultOptions())
	h := server.New(c, "v")

	for query, want := range map[string]int{"author=@me": http.StatusNotImplemented, "author=alice": http.StatusOK} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/changes?repo=github.com/o/r&"+query, nil))
		if rec.Code != want {
			t.Errorf("%s = %d, want %d", query, rec.Code, want)
		}
	}
}

func TestStateAndLimit(t *testing.T) {
	h := setup(t)
	merged, closed := change(5, "a"), change(6, "a")
	merged.State, closed.State = forge.StateMerged, forge.StateClosed
	h.fake.SetChanges(repo, []forge.Change{
		authored(1, "a", "x"), authored(2, "a", "y"), authored(3, "a", "x"), authored(4, "b", "x"), merged, closed,
	})

	for _, tc := range []struct {
		query string
		code  int
		want  []int
	}{
		{"head=a&state=merged", 200, []int{5}},
		{"head=a&state=closed", 200, []int{6}},
		{"head=a&state=open", 200, []int{3, 2, 1}},
		{"head=a&state=all", 200, []int{6, 5, 3, 2, 1}},
		{"head=a&state=all&limit=2", 200, []int{6, 5}},
		{"head=a&state=all&limit=100", 200, []int{6, 5, 3, 2, 1}},
		{"state=open", 200, []int{4, 3, 2, 1}},
		{"limit=2", 200, []int{4, 3}},
		{"state=open&limit=1", 200, []int{4}},
		{"author=x&limit=2", 200, []int{4, 3}},
		{"author=x&head=a&state=all&limit=1", 200, []int{3}},
		{"state=closed", 400, nil},
		{"state=merged", 400, nil},
		{"state=all", 400, nil},
		{"state=bogus&head=a", 400, nil},
		{"head=a&state=bogus", 400, nil},
		{"limit=0", 400, nil},
		{"limit=101", 400, nil},
		{"limit=-1", 400, nil},
		{"limit=x", 400, nil},
	} {
		code, got := getList(t, h.sock, tc.query)
		if code != tc.code {
			t.Errorf("%s = %d, want %d", tc.query, code, tc.code)
			continue
		}
		if code == 200 && !slices.Equal(numbers(got.Changes), tc.want) {
			t.Errorf("%s = %v, want %v", tc.query, numbers(got.Changes), tc.want)
		}
	}
	if _, got := getList(t, h.sock, "head=a"); len(got.Changes) != 5 {
		t.Errorf("head without state = %v, want all five states", numbers(got.Changes))
	}
}

func TestIncludeConversationOnList(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{authored(1, "a", "x"), authored(2, "a", "y"), authored(3, "a", "x")})
	h.fake.SetConversation(forge.ChangeRef{Repo: repo, Number: 3}, forge.Conversation{
		ReviewThreads: []forge.ReviewThread{{ID: "t3"}},
	})

	code, got := getList(t, h.sock, "author=x&include=conversation")
	if code != http.StatusOK || !slices.Equal(numbers(got.Changes), []int{3, 1}) {
		t.Fatalf("list = %d %v", code, numbers(got.Changes))
	}
	for _, c := range got.Changes {
		if c.Conversation == nil {
			t.Fatalf("change %d has no conversation", c.Number)
		}
	}
	if got.Changes[0].Conversation == nil {
		t.Fatal("change 3 has no conversation")
	}
	if th := got.Changes[0].Conversation.ReviewThreads; len(th) != 1 || th[0].ID != "t3" {
		t.Fatalf("change 3 threads = %+v", th)
	}
	if n := h.fake.Calls("Conversations"); n != 1 {
		t.Fatalf("Conversations calls = %d, want 1 for the whole set", n)
	}
	if n := h.fake.Calls("GetMany"); n != 0 {
		t.Fatalf("GetMany calls = %d, want 0: the list read already holds the changes", n)
	}

	// Within max-age neither the list nor the conversations are fetched again.
	if code, _ = getList(t, h.sock, "author=x&include=conversation"); code != http.StatusOK {
		t.Fatalf("second list = %d", code)
	}
	if lc, cc, gm := h.fake.Calls("ListOpen"), h.fake.Calls("Conversations"), h.fake.Calls("GetMany"); lc != 1 || cc != 1 || gm != 0 {
		t.Fatalf("calls ListOpen=%d Conversations=%d GetMany=%d, want 1 1 0", lc, cc, gm)
	}

	_, plain := getList(t, h.sock, "")
	for _, c := range plain.Changes {
		if c.Conversation != nil {
			t.Fatalf("change %d carries a conversation without include", c.Number)
		}
	}
}

func TestIncludeConversationLimitsAfterFilters(t *testing.T) {
	h := setup(t)
	var cs []forge.Change
	for n := 1; n <= 51; n++ {
		cs = append(cs, authored(n, "a", "x"))
	}
	h.fake.SetChanges(repo, cs)

	if code, _ := getList(t, h.sock, "include=conversation"); code != http.StatusBadRequest {
		t.Errorf("51 changes = %d, want 400", code)
	}
	code, body := rawGetBody(t, h.sock, "/v1/changes?repo=github.com/o/r&include=conversation")
	if code != http.StatusBadRequest || !bytes.Contains(body, []byte("too many changes for include=conversation")) {
		t.Errorf("body = %s", body)
	}
	if code, got := getList(t, h.sock, "include=conversation&limit=50"); code != http.StatusOK || len(got.Changes) != 50 {
		t.Errorf("limit=50 = %d with %d changes, want 200 with 50", code, len(got.Changes))
	}
	if code, _ := getList(t, h.sock, "include=conversation&author=nobody"); code != http.StatusOK {
		t.Errorf("filtered to none = %d, want 200", code)
	}

	// include=commits is bounded the same way: it costs one commits fetch per change.
	if code, _ := getList(t, h.sock, "include=commits"); code != http.StatusBadRequest {
		t.Errorf("51 changes with include=commits = %d, want 400", code)
	}
	if code, body := rawGetBody(t, h.sock, "/v1/changes?repo=github.com/o/r&include=commits"); code != http.StatusBadRequest ||
		!bytes.Contains(body, []byte("too many changes for include=commits")) {
		t.Errorf("commits body = %s, want 400 naming include=commits", body)
	}
	if code, got := getList(t, h.sock, "include=commits&limit=50"); code != http.StatusOK || len(got.Changes) != 50 {
		t.Errorf("limit=50 with commits = %d with %d changes, want 200 with 50", code, len(got.Changes))
	}
	if code, _ := getList(t, h.sock, "include=commits&author=nobody"); code != http.StatusOK {
		t.Errorf("commits filtered to none = %d, want 200", code)
	}
}

func TestIncludeValidation(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{change(1, "a")})
	h.fake.SetSearch("is:open", []forge.Change{change(1, "a")})
	for path, want := range map[string]int{
		"/v1/changes?repo=github.com/o/r&include=conversation":                 200,
		"/v1/changes?repo=github.com/o/r&include=conversation,conversation":    200,
		"/v1/changes?repo=github.com/o/r&include=bogus":                        400,
		"/v1/changes?repo=github.com/o/r&include=conversation,bogus":           400,
		"/v1/change?repo=github.com/o/r&number=1&include=conversation":         200,
		"/v1/change?repo=github.com/o/r&number=1&include=bogus":                400,
		"/v1/search?forge=github&q=is:open&include=conversation":               400,
		"/v1/changes?repo=github.com/o/r&include=checks":                       200,
		"/v1/changes?repo=github.com/o/r&include=conversation,checks":          200,
		"/v1/changes?repo=github.com/o/r&include=checks,bogus":                 400,
		"/v1/change?repo=github.com/o/r&number=1&include=checks":               200,
		"/v1/search?forge=github&q=is:open&include=checks":                     200,
		"/v1/search?forge=github&q=is:open&include=checks,conversation":        400,
		"/v1/search?forge=github&q=is:open&include=bogus":                      400,
		"/v1/search?forge=github&q=is:open":                                    200,
		"/v1/changes?repo=github.com/o/r&include=commits":                      200,
		"/v1/changes?repo=github.com/o/r&include=commits,conversation":         200,
		"/v1/changes?repo=github.com/o/r&include=commits,checks":               200,
		"/v1/changes?repo=github.com/o/r&include=commits,bogus":                400,
		"/v1/change?repo=github.com/o/r&number=1&include=commits":              200,
		"/v1/change?repo=github.com/o/r&number=1&include=commits,checks":       200,
		"/v1/change?repo=github.com/o/r&number=1&include=conversation,commits": 200,
		"/v1/search?forge=github&q=is:open&include=commits":                    400,
		"/v1/search?forge=github&q=is:open&include=checks,commits":             400,
	} {
		if got := rawGet(t, h.sock, path); got != want {
			t.Errorf("GET %s = %d, want %d", path, got, want)
		}
	}
}

func TestIncludeChecksServesChecks(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{change(1, "feat-a")})
	h.fake.SetSearch("is:open", []forge.Change{change(1, "feat-a")})
	ctx := context.Background()
	o := client.ReadOptions{Checks: true}

	open, err := h.cl.ListOpen(ctx, repo, o)
	if err != nil {
		t.Fatal(err)
	}
	br, err := h.cl.ByBranch(ctx, repo, "feat-a", o)
	if err != nil {
		t.Fatal(err)
	}
	one, err := h.cl.Change(ctx, repo, 1, o)
	if err != nil {
		t.Fatal(err)
	}
	found, err := h.cl.Search(ctx, "github", "is:open", 10, o)
	if err != nil {
		t.Fatal(err)
	}
	all := slices.Concat(open, br, []forge.Change{one}, found)
	if len(open) != 1 || len(br) != 1 || len(found) != 1 {
		t.Fatalf("lengths = %d %d %d", len(open), len(br), len(found))
	}
	for _, c := range all {
		if c.Checks.Omitted || c.Checks.Rollup != forge.RollupPass {
			t.Errorf("#%d checks = %+v, want served", c.Number, c.Checks)
		}
	}
}

func TestIncludeConversationOnChange(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{change(1, "a")})
	h.fake.SetConversation(forge.ChangeRef{Repo: repo, Number: 1}, forge.Conversation{
		Comments: []forge.Comment{{ID: "c1", Body: "hi"}},
	})

	code, body := rawGetBody(t, h.sock, "/v1/change?repo=github.com/o/r&number=1&include=conversation")
	var got listResponse
	if err := json.Unmarshal(body, &got); err != nil || code != http.StatusOK || len(got.Changes) != 1 {
		t.Fatalf("change = %d %s %v", code, body, err)
	}
	if conv := got.Changes[0].Conversation; conv == nil || len(conv.Comments) != 1 || conv.Comments[0].Body != "hi" {
		t.Fatalf("conversation = %+v", conv)
	}
	if n := h.fake.Calls("GetMany"); n != 1 {
		t.Fatalf("GetMany calls = %d, want 1 (read once, conversation reuses it)", n)
	}

	if code, _ := rawGetBody(t, h.sock, "/v1/change?repo=github.com/o/r&number=2&include=conversation"); code != http.StatusNotFound {
		t.Fatalf("absent change = %d, want 404", code)
	}
}

func TestIncludeCommitsOnListAndChange(t *testing.T) {
	h := setup(t)
	h.fake.SetChanges(repo, []forge.Change{change(1, "a"), change(2, "b")})
	h.fake.SetCommits(forge.ChangeRef{Repo: repo, Number: 2}, []forge.Commit{})
	h.fake.SetCommits(forge.ChangeRef{Repo: repo, Number: 1}, []forge.Commit{
		{OID: "sha1", MessageHeadline: "first", Authors: []forge.CommitAuthor{{ID: "U1", Login: "noam", Name: "Noam Example", Email: "noam@example.com"}}},
		{OID: "sha2", MessageHeadline: "second"},
	})

	code, body := rawGetBody(t, h.sock, "/v1/changes?repo=github.com/o/r&include=commits")
	var got listResponse
	if err := json.Unmarshal(body, &got); err != nil || code != http.StatusOK || len(got.Changes) != 2 {
		t.Fatalf("list = %d %s %v", code, body, err)
	}
	byNum := map[int]forge.Change{}
	for _, c := range got.Changes {
		byNum[c.Number] = c
	}
	if len(byNum) != 2 {
		t.Fatalf("list = %d %v, want changes 1 and 2", code, numbers(got.Changes))
	}
	if cs := byNum[1].Commits; len(cs) != 2 || cs[0].OID != "sha1" || cs[0].MessageHeadline != "first" || cs[1].OID != "sha2" {
		t.Fatalf("change 1 commits = %+v", cs)
	}
	if a := byNum[1].Commits[0].Authors; len(a) != 1 || a[0].ID != "U1" || a[0].Login != "noam" || a[0].Email != "noam@example.com" {
		t.Fatalf("commit authors = %+v", a)
	}
	// A change with no commits of its own keeps an empty, non-nil list on the
	// wire, so a reader can tell it from a list that was never fetched.
	if cs := byNum[2].Commits; cs == nil || len(cs) != 0 {
		t.Fatalf("change 2 commits = %#v, want empty non-nil", cs)
	}
	if n := h.fake.Calls("Commits"); n != 1 {
		t.Fatalf("Commits calls = %d, want 1 for the whole set", n)
	}
	if n := h.fake.Calls("GetMany"); n != 0 {
		t.Fatalf("GetMany calls = %d, want 0: the list read already holds the changes", n)
	}

	_, plain := getList(t, h.sock, "")
	for _, c := range plain.Changes {
		if c.Commits != nil {
			t.Fatalf("change %d carries commits without include", c.Number)
		}
	}

	// The single read takes the same include, and combines with checks.
	code, body = rawGetBody(t, h.sock, "/v1/change?repo=github.com/o/r&number=1&include=commits,checks")
	var one listResponse
	if err := json.Unmarshal(body, &one); err != nil || code != http.StatusOK || len(one.Changes) != 1 {
		t.Fatalf("change = %d %s %v", code, body, err)
	}
	if cs := one.Changes[0].Commits; len(cs) != 2 || cs[1].OID != "sha2" {
		t.Fatalf("change commits = %+v", cs)
	}
	if one.Changes[0].Checks.Omitted {
		t.Fatalf("checks = %+v, want served with include=commits,checks", one.Changes[0].Checks)
	}

	// Every include composes with every other: each one attaches its own field
	// to the changes it is given, so a second include cannot drop the first.
	h.fake.SetConversation(forge.ChangeRef{Repo: repo, Number: 1}, forge.Conversation{
		Comments: []forge.Comment{{ID: "c1", Body: "hi"}},
	})
	for _, inc := range []string{"conversation,commits", "commits,conversation"} {
		code, body = rawGetBody(t, h.sock, "/v1/change?repo=github.com/o/r&number=1&include="+inc)
		var both listResponse
		if err := json.Unmarshal(body, &both); err != nil || code != http.StatusOK || len(both.Changes) != 1 {
			t.Fatalf("change include=%s = %d %s %v", inc, code, body, err)
		}
		if conv := both.Changes[0].Conversation; conv == nil || len(conv.Comments) != 1 || conv.Comments[0].Body != "hi" {
			t.Fatalf("change include=%s conversation = %+v, want the conversation kept beside the commits", inc, conv)
		}
		if cs := both.Changes[0].Commits; len(cs) != 2 || cs[1].OID != "sha2" {
			t.Fatalf("change include=%s commits = %+v, want the commits kept beside the conversation", inc, cs)
		}
	}
}

func TestIncludeConversationUnsupportedProviderIs501(t *testing.T) {
	fake := forgetest.New()
	fake.SetChanges(repo, []forge.Change{change(1, "a")})
	c := cache.New(map[string]forge.Provider{"github/github.com": struct{ forge.Provider }{fake}}, cache.DefaultOptions())
	rec := httptest.NewRecorder()
	server.New(c, "v").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/changes?repo=github.com/o/r&include=conversation", nil))
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("status = %d, want 501", rec.Code)
	}
}

func TestStatusReportsPausedUntil(t *testing.T) {
	h := setup(t)
	until := h.clk.Now().Add(time.Hour)
	h.fake.SetError("GetMany", &forge.RateLimitError{RetryAfter: until})
	if _, err := h.cl.Change(context.Background(), repo, 1, client.ReadOptions{}); err == nil {
		t.Fatal("Change succeeded, want a rate-limit error")
	}
	st, err := h.cl.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var stats cache.Stats
	if err := json.Unmarshal(st.Stats, &stats); err != nil {
		t.Fatal(err)
	}
	if got := stats.PausedUntil["github/github.com"]; !got.Equal(until) {
		t.Fatalf("PausedUntil = %v, want %v", got, until)
	}
}

func getJSON(t *testing.T, sock, path string, want int) map[string]json.RawMessage {
	t.Helper()
	code, body := rawGetBody(t, sock, path)
	if code != want {
		t.Fatalf("GET %s = %d, want %d: %s", path, code, want, body)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("GET %s body %q: %v", path, body, err)
	}
	return m
}

func TestRefChecksRoute(t *testing.T) {
	h := setup(t)
	h.fake.SetRefChecks(repo, "main", forge.RefChecks{
		Repo: repo, Ref: "main", SHA: "abc",
		Checks: forge.Checks{Rollup: forge.RollupPass, Runs: []forge.CheckRun{{Kind: "check", Name: "build"}}},
	})
	m := getJSON(t, h.sock, "/v1/ref-checks?repo=github.com/o/r&ref=main", 200)
	for _, k := range []string{"ref", "sha", "checks", "fetchedAt"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing key %q in %v", k, m)
		}
	}
	if string(m["sha"]) != `"abc"` || string(m["ref"]) != `"main"` {
		t.Errorf("ref/sha = %s/%s", m["ref"], m["sha"])
	}

}

func TestRefChecksKeepsQualifiedRef(t *testing.T) {
	h := setup(t)
	h.fake.SetRefChecks(repo, "refs/heads/main", forge.RefChecks{Repo: repo, Ref: "refs/heads/main", SHA: "abc"})
	m := getJSON(t, h.sock, "/v1/ref-checks?repo=github.com/o/r&ref=refs/heads/main", 200)
	if string(m["ref"]) != `"refs/heads/main"` {
		t.Errorf("ref = %s, want refs/heads/main", m["ref"])
	}
	getJSON(t, h.sock, "/v1/ref-checks?repo=github.com/o/r&ref=main", 404)
}

func TestRefChecksRejectsEmptyQualifiedRef(t *testing.T) {
	h := setup(t)
	for _, ref := range []string{"refs/heads/", "refs/tags/"} {
		getJSON(t, h.sock, "/v1/ref-checks?repo=github.com/o/r&ref="+ref, 400)
	}
}

func TestRefChecksUnknownRefIsJSON404(t *testing.T) {
	h := setup(t)
	m := getJSON(t, h.sock, "/v1/ref-checks?repo=github.com/o/r&ref=nope", 404)
	if len(m["error"]) == 0 {
		t.Errorf("404 body has no error: %v", m)
	}
}

func TestRunsRoute(t *testing.T) {
	h := setup(t)
	m := getJSON(t, h.sock, "/v1/runs?repo=github.com/o/r", 200)
	if string(m["runs"]) != "[]" || string(m["truncated"]) != "false" {
		t.Errorf("empty runs = %s truncated=%s", m["runs"], m["truncated"])
	}
	if _, ok := m["fetchedAt"]; !ok {
		t.Error("missing fetchedAt")
	}

	var runs []forge.Run
	for i := range 101 {
		b := "main"
		if i%2 == 1 {
			b = "dev"
		}
		runs = append(runs, forge.Run{ID: int64(1000 - i), Branch: b})
	}
	h.fake.SetRuns(repo, runs)

	decode := func(path string) (got []forge.Run, truncated bool) {
		m := getJSON(t, h.sock, path+"&max_age=0", 200)
		if err := json.Unmarshal(m["runs"], &got); err != nil {
			t.Fatal(err)
		}
		return got, string(m["truncated"]) == "true"
	}
	got, truncated := decode("/v1/runs?repo=github.com/o/r&limit=3")
	if len(got) != 3 || !truncated {
		t.Errorf("limit=3: len=%d truncated=%v, want 3 and truncated by the fetch", len(got), truncated)
	}
	got, _ = decode("/v1/runs?repo=github.com/o/r")
	if len(got) != 100 {
		t.Errorf("default limit len = %d, want 100", len(got))
	}
	got, truncated = decode("/v1/runs?repo=github.com/o/r&branch=refs/heads/dev")
	if truncated || len(got) != 50 {
		t.Errorf("branch=dev: len=%d truncated=%v, want 50 false", len(got), truncated)
	}
	for _, r := range got {
		if r.Branch != "dev" {
			t.Errorf("run %d on branch %q", r.ID, r.Branch)
		}
	}
}

func TestRunRoute(t *testing.T) {
	h := setup(t)
	h.fake.SetRuns(repo, []forge.Run{{ID: 7, Name: "ci", Branch: "main"}})
	m := getJSON(t, h.sock, "/v1/run?repo=github.com/o/r&id=7", 200)
	var run forge.Run
	if err := json.Unmarshal(m["run"], &run); err != nil || run.ID != 7 || run.Name != "ci" {
		t.Errorf("run = %+v err=%v", run, err)
	}
	if _, ok := m["fetchedAt"]; !ok {
		t.Error("missing fetchedAt")
	}
	m = getJSON(t, h.sock, "/v1/run?repo=github.com/o/r&id=8", 404)
	if len(m["error"]) == 0 {
		t.Errorf("404 body has no error: %v", m)
	}
}

func TestJobRoute(t *testing.T) {
	h := setup(t)
	h.fake.SetJob(repo, forge.Job{ID: 9, RunID: 7, Name: "build"})
	m := getJSON(t, h.sock, "/v1/job?repo=github.com/o/r&id=9", 200)
	var job forge.Job
	if err := json.Unmarshal(m["job"], &job); err != nil || job.ID != 9 || job.Name != "build" {
		t.Errorf("job = %+v err=%v", job, err)
	}
	if _, ok := m["fetchedAt"]; !ok {
		t.Error("missing fetchedAt")
	}
	getJSON(t, h.sock, "/v1/job?repo=github.com/o/r&id=10", 404)
}

func TestInvalidateByBranchKeepsBranchVerbatim(t *testing.T) {
	h := setup(t)
	ctx := context.Background()
	h.fake.SetChanges(repo, []forge.Change{change(1, "refs/heads/x")})
	if _, err := h.cl.ByBranch(ctx, repo, "refs/heads/x", client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	keys := func() int {
		st, err := h.cl.Status(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var stats cache.Stats
		if err := json.Unmarshal(st.Stats, &stats); err != nil {
			t.Fatal(err)
		}
		return stats.Keys
	}
	before := keys()
	if err := h.cl.Invalidate(ctx, forge.ByBranch(repo, "refs/heads/x")); err != nil {
		t.Fatal(err)
	}
	if after := keys(); after != before {
		t.Errorf("Keys = %d after invalidating the by-branch key, want %d: the branch was rewritten", after, before)
	}
}

func TestInvalidateActionsKeys(t *testing.T) {
	h := setup(t)
	h.fake.SetRefChecks(repo, "main", forge.RefChecks{Repo: repo, Ref: "main", SHA: "abc"})
	h.fake.SetRuns(repo, []forge.Run{{ID: 7, Branch: "main"}})
	h.fake.SetJob(repo, forge.Job{ID: 9, RunID: 7})
	for _, k := range []forge.Key{
		forge.RefChecksKey(repo, "main"),
		forge.RefChecksKey(repo, "refs/heads/main"),
		forge.RunsKey(repo, ""),
		forge.RunsKey(repo, "refs/heads/main"),
		forge.RunKey(repo, 7),
		forge.JobKey(repo, 9),
	} {
		if err := h.cl.Invalidate(context.Background(), k); err != nil {
			t.Errorf("Invalidate(%v): %v", k, err)
		}
	}
}

type rawWatch struct {
	resp *http.Response
	sc   *bufio.Scanner
}

func openWatch(t *testing.T, sock, query string) (int, *rawWatch) {
	t.Helper()
	ctx, cancel := context.WithCancel(watchCtx(t))
	t.Cleanup(cancel)
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://forged/v1/watch?repo=github.com/o/r&"+query, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp.StatusCode, &rawWatch{resp: resp, sc: bufio.NewScanner(resp.Body)}
}

func (w *rawWatch) next(t *testing.T) forge.ChangeEvent {
	t.Helper()
	got := make(chan forge.ChangeEvent, 1)
	go func() {
		var ev forge.ChangeEvent
		if w.sc.Scan() {
			_ = json.Unmarshal(w.sc.Bytes(), &ev)
		}
		got <- ev
	}()
	select {
	case ev := <-got:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for watch event")
	}
	return forge.ChangeEvent{}
}

func TestWatchTargetHeader(t *testing.T) {
	h := setup(t)
	for query, want := range map[string]string{
		"number=1":                            "pr",
		"":                                    "pr",
		"ref=main":                            "ref",
		"ref=refs/heads/main":                 "ref",
		"run=5":                               "run",
		"run=5&types=run.completed":           "run",
		"ref=HEAD&types=ref_checks.completed": "ref",
	} {
		code, w := openWatch(t, h.sock, query)
		if code != http.StatusOK {
			t.Errorf("watch %q = %d, want 200", query, code)
			continue
		}
		if got := w.resp.Header.Get("X-Forged-Target"); got != want {
			t.Errorf("watch %q X-Forged-Target = %q, want %q", query, got, want)
		}
	}
}

func TestWatchTargetRejectsBadParams(t *testing.T) {
	h := setup(t)
	for query, msg := range map[string]string{
		"ref=main&number=1":                        "",
		"run=5&number=1":                           "",
		"ref=main&run=5":                           "",
		"run=0":                                    "",
		"run=-3":                                   "",
		"run=abc":                                  "",
		"types=run.created&run=5":                  `event type "run.created" does not apply to this target`,
		"types=ref_checks.completed&number=1":      `event type "ref_checks.completed" does not apply to this target`,
		"types=ref_checks.completed":               `event type "ref_checks.completed" does not apply to this target`,
		"types=state.changed&ref=main":             `event type "state.changed" does not apply to this target`,
		"types=bogus&ref=main":                     `unknown event type "bogus"`,
		"ref=refs/heads/":                          `invalid ref "refs/heads/"`,
		"ref=refs/tags/":                           `invalid ref "refs/tags/"`,
		"ref=HEAD&types=run.completed":             "run events need a branch ref",
		"ref=HEAD&types=run.created,run.completed": "run events need a branch ref",
		"ref=0123456789abcdef0123456789abcdef01234567&types=run.created": "run events need a branch ref",
	} {
		code, w := openWatch(t, h.sock, query)
		if code != http.StatusBadRequest {
			t.Errorf("watch %q = %d, want 400", query, code)
			continue
		}
		body, err := io.ReadAll(w.resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		var e struct{ Error string }
		if err := json.Unmarshal(body, &e); err != nil {
			t.Fatalf("decode %s: %v", body, err)
		}
		if !strings.Contains(e.Error, msg) {
			t.Errorf("watch %q error = %q, want it to contain %q", query, e.Error, msg)
		}
	}
}

func TestWatchRefEndToEnd(t *testing.T) {
	h := setup(t)
	hot := cache.DefaultOptions().HotInterval
	ctx := context.Background()
	rc := func(r forge.Rollup) forge.RefChecks {
		return forge.RefChecks{Repo: repo, Ref: "main", SHA: "abc", Checks: forge.Checks{Rollup: r}}
	}
	h.fake.SetRefChecks(repo, "main", rc(forge.RollupPending))

	var prTypes []string
	for _, ty := range []forge.EventType{
		forge.EventChecksStarted, forge.EventChecksCompleted, forge.EventReviewSubmitted,
		forge.EventReviewDecisionChanged, forge.EventStateChanged, forge.EventDraftChanged,
		forge.EventHeadChanged, forge.EventMergeableChanged,
	} {
		prTypes = append(prTypes, string(ty))
	}
	_, prWatch := openWatch(t, h.sock, "types="+strings.Join(prTypes, ","))
	_, w := openWatch(t, h.sock, "ref=main&types=ref_checks.completed")

	h.clk.Advance(hot)
	h.cache.Tick(ctx) // seeds the baseline
	h.fake.SetRefChecks(repo, "main", rc(forge.RollupPass))
	h.clk.Advance(hot)
	h.cache.Tick(ctx)

	ev := w.next(t)
	if ev.Type != forge.EventRefChecksCompleted || ev.Repo != repo || ev.Ref != "main" || ev.Number != 0 || ev.Old != "pending" || ev.New != "pass" {
		t.Fatalf("event = %+v", ev)
	}

	got := make(chan struct{})
	go func() {
		if prWatch.sc.Scan() {
			close(got)
		}
	}()
	select {
	case <-got:
		t.Fatalf("repo-wide PR watch received %s", prWatch.sc.Bytes())
	case <-time.After(200 * time.Millisecond):
	}
}
