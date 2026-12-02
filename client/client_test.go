package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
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

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

func serve(t *testing.T, h http.Handler) string {
	t.Helper()
	sock := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sock
}

func TestRoundTripAgainstRealServer(t *testing.T) {
	fake := forgetest.New()
	o := cache.DefaultOptions()
	o.Clock = clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	o.BatchWindow = 0
	c := cache.New(map[string]forge.Provider{"github/github.com": fake}, o)
	fake.SetChanges(repo, []forge.Change{{Repo: repo, Number: 7, Title: "t", State: forge.StateOpen, Stack: &forge.Stack{Number: 3, Size: 4, BaseRef: "main", Position: 2}}})

	cl := client.New(serve(t, server.New(c, "v1")))
	got, err := cl.Change(context.Background(), repo, 7, client.ReadOptions{})
	if err != nil || got.Number != 7 || got.Title != "t" || got.Stack == nil || *got.Stack != (forge.Stack{Number: 3, Size: 4, BaseRef: "main", Position: 2}) {
		t.Fatalf("Change = %+v, %v", got, err)
	}
}

type captured struct {
	mu    sync.Mutex
	path  string
	query url.Values
}

func (c *captured) get() (string, url.Values) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.path, c.query
}

func TestRequestParams(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"changes": []forge.Change{}})
	}))
	cl := client.New(sock)
	ctx := context.Background()
	maxAge := 90 * time.Second

	if _, err := cl.ListOpen(ctx, repo, client.ReadOptions{MaxAge: &maxAge, Focus: true}); err != nil {
		t.Fatal(err)
	}
	path, q := got.get()
	if path != "/v1/changes" || q.Get("repo") != "github.com/o/r" || q.Get("state") != "open" || q.Get("focus") != "1" || q.Get("max_age") == "" {
		t.Fatalf("ListOpen request = %s?%v", path, q)
	}

	if _, err := cl.ByBranch(ctx, repo, "feat/x", client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	path, q = got.get()
	if path != "/v1/changes" || q.Get("head") != "feat/x" || q.Has("max_age") || q.Has("focus") {
		t.Fatalf("ByBranch request = %s?%v", path, q)
	}
}

func TestAPIErrorCarriesStatusAndMessage(t *testing.T) {
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream said no"}`))
	}))
	_, err := client.New(sock).ListOpen(context.Background(), repo, client.ReadOptions{})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 502 || apiErr.Message != "upstream said no" {
		t.Fatalf("err = %v", err)
	}
}

func TestDefaultSocket(t *testing.T) {
	t.Setenv("FORGED_SOCKET", "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1")
	if got, want := client.DefaultSocket(), "/run/user/1/forged/forged.sock"; got != want {
		t.Fatalf("DefaultSocket = %q, want %q", got, want)
	}
	t.Setenv("FORGED_SOCKET", "/x/y.sock")
	if got := client.DefaultSocket(); got != "/x/y.sock" {
		t.Fatalf("DefaultSocket with override = %q", got)
	}
}

func TestSubscribeSendsParamsAndClosesWhenStreamEnds(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		enc := json.NewEncoder(w)
		_ = enc.Encode(forge.ChangeEvent{Seq: 8, Type: forge.EventStateChanged, Repo: repo, Number: 3, New: "merged"})
		_ = enc.Encode(forge.ChangeEvent{Seq: 9, Type: forge.EventResync})
	}))
	cl := client.New(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	since := uint64(7)
	ch, err := cl.Subscribe(ctx, client.SubscribeOptions{
		Repo: repo, Number: 3, Since: &since,
		Types: []forge.EventType{forge.EventStateChanged, forge.EventResync},
	})
	if err != nil {
		t.Fatal(err)
	}
	var evs []forge.ChangeEvent
	for ev := range ch {
		evs = append(evs, ev)
	}
	if len(evs) != 2 || evs[0].Seq != 8 || evs[0].New != "merged" || evs[1].Type != forge.EventResync {
		t.Fatalf("events = %+v", evs)
	}
	path, q := got.get()
	if path != "/v1/watch" || q.Get("repo") != "github.com/o/r" || q.Get("number") != "3" ||
		q.Get("types") != "state.changed,resync" || q.Get("since") != "7" {
		t.Fatalf("request = %s?%v", path, q)
	}

	zero := uint64(0)
	if _, err := cl.Subscribe(ctx, client.SubscribeOptions{Repo: repo, Since: &zero}); err != nil {
		t.Fatal(err)
	}
	if _, q := got.get(); q.Get("since") != "0" || q.Has("number") || q.Has("types") {
		t.Fatalf("zero-since request = %v", q)
	}
	if _, err := cl.Subscribe(ctx, client.SubscribeOptions{Repo: repo}); err != nil {
		t.Fatal(err)
	}
	if _, q := got.get(); q.Has("since") {
		t.Fatalf("nil-since request = %v", q)
	}
}

func TestSubscribeAgainstRealServerHonoursSince(t *testing.T) {
	fake := forgetest.New()
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	o := cache.DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	c := cache.New(map[string]forge.Provider{"github/github.com": fake}, o)
	cl := client.New(serve(t, server.New(c, "v1")))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	ch := forge.Change{Repo: repo, Number: 7, State: forge.StateOpen}
	fake.SetChanges(repo, []forge.Change{ch})
	if _, err := cl.Change(ctx, repo, 7, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	ch.State = forge.StateMerged
	fake.SetChanges(repo, []forge.Change{ch})
	if err := cl.Invalidate(ctx, forge.ChangeKey(repo, 7)); err != nil {
		t.Fatal(err)
	}

	since := uint64(clk.Now().UnixMicro())
	events, err := cl.Subscribe(ctx, client.SubscribeOptions{Repo: repo, Number: 7, Since: &since})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev, ok := <-events:
		if !ok || ev.Type != forge.EventStateChanged || ev.Number != 7 {
			t.Fatalf("event = %+v, ok=%v", ev, ok)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no replayed event")
	}
}

func TestDefaultSocketUnsetFailsUnavailable(t *testing.T) {
	t.Setenv("FORGED_SOCKET", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	dir := shortDir(t)
	if err := os.Mkdir(filepath.Join(dir, "forged"), 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, "forged", "forged.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{}"))
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	t.Chdir(dir)

	if _, err := client.New("").Status(context.Background()); !errors.Is(err, client.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable (dialled a path relative to the cwd)", err)
	}
}

// oldDaemon answers every list as a daemon that predates author, include,
// state and limit would: all changes in ascending order, no echo, plus a field
// this client has never heard of.
func oldDaemon(t *testing.T, cs []forge.Change) *client.Client {
	t.Helper()
	body, err := json.Marshal(map[string]any{"changes": cs, "futureField": map[string]int{"x": 1}})
	if err != nil {
		t.Fatal(err)
	}
	return client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body)
	})))
}

func chg(n int, state forge.State, login string) forge.Change {
	c := forge.Change{Repo: repo, Number: n, State: state}
	c.Author.Login = login
	return c
}

func numbers(cs []forge.Change) []int {
	out := make([]int, len(cs))
	for i, c := range cs {
		out[i] = c.Number
	}
	return out
}

func TestListRequestParams(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"changes": []forge.Change{}, "author": "me"})
	}))
	cl := client.New(sock)
	ctx := context.Background()

	for _, tc := range []struct {
		name string
		q    client.ListQuery
		o    client.ReadOptions
		want url.Values
	}{
		{"open", client.ListQuery{}, client.ReadOptions{}, url.Values{"repo": {"github.com/o/r"}, "state": {"open"}}},
		{"branch", client.ListQuery{Head: "b"}, client.ReadOptions{}, url.Values{"repo": {"github.com/o/r"}, "head": {"b"}}},
		{"all knobs", client.ListQuery{Head: "b", Author: "@me", State: "merged", Limit: 3}, client.ReadOptions{Conversation: true},
			url.Values{"repo": {"github.com/o/r"}, "head": {"b"}, "author": {"@me"}, "state": {"merged"}, "limit": {"3"}, "include": {"conversation"}}},
	} {
		if _, err := cl.List(ctx, repo, tc.q, tc.o); err != nil && !errors.Is(err, client.ErrStaleDaemon) {
			t.Fatalf("%s: %v", tc.name, err)
		}
		path, q := got.get()
		if path != "/v1/changes" || q.Encode() != tc.want.Encode() {
			t.Errorf("%s: request = %s?%v, want %v", tc.name, path, q, tc.want)
		}
	}

	if _, err := cl.Change(ctx, repo, 7, client.ReadOptions{Conversation: true}); !errors.Is(err, client.ErrNotFound) {
		t.Fatal(err)
	}
	if path, q := got.get(); path != "/v1/change" || q.Get("include") != "conversation" {
		t.Errorf("Change request = %s?%v", path, q)
	}

	conv := client.ReadOptions{Conversation: true}
	if _, err := cl.Search(ctx, "github", "is:open", 5, conv); err != nil {
		t.Fatal(err)
	}
	if path, q := got.get(); path != "/v1/search" || q.Has("include") {
		t.Errorf("Search request = %s?%v, must not send include", path, q)
	}
	if _, err := cl.ListOpen(ctx, repo, conv); err != nil {
		t.Fatal(err)
	}
	if _, q := got.get(); q.Has("include") {
		t.Errorf("ListOpen request = %v, must not send include", q)
	}
}

func TestListOldDaemonCannotYieldWrongData(t *testing.T) {
	ctx := context.Background()
	all := []forge.Change{
		chg(1, forge.StateOpen, "alice"), chg(2, forge.StateMerged, "bob"), chg(3, forge.StateOpen, "alice"),
		chg(4, forge.StateClosed, "alice"), chg(5, forge.StateOpen, "bob"),
	}
	cl := oldDaemon(t, all)

	if _, err := cl.List(ctx, repo, client.ListQuery{Author: "alice"}, client.ReadOptions{}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("author without echo: err = %v, want ErrStaleDaemon", err)
	}
	if _, err := cl.List(ctx, repo, client.ListQuery{Author: "@me"}, client.ReadOptions{}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("@me without echo: err = %v, want ErrStaleDaemon", err)
	}
	if _, err := cl.List(ctx, repo, client.ListQuery{}, client.ReadOptions{Conversation: true}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("include ignored: err = %v, want ErrStaleDaemon", err)
	}
	if _, err := cl.Change(ctx, repo, 1, client.ReadOptions{Conversation: true}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("Change include ignored: err = %v, want ErrStaleDaemon", err)
	}

	for _, tc := range []struct {
		name string
		q    client.ListQuery
		want []int
	}{
		{"default is open, newest first", client.ListQuery{}, []int{5, 3, 1}},
		{"limit", client.ListQuery{Limit: 2}, []int{5, 3}},
		{"head without state keeps every state", client.ListQuery{Head: "b"}, []int{1, 2, 3, 4, 5}},
		{"head with limit sorts newest first", client.ListQuery{Head: "b", Limit: 2}, []int{5, 4}},
		{"merged", client.ListQuery{Head: "b", State: "merged"}, []int{2}},
		{"closed", client.ListQuery{Head: "b", State: "closed"}, []int{4}},
		{"all with limit", client.ListQuery{Head: "b", State: "all", Limit: 3}, []int{5, 4, 3}},
	} {
		got, err := cl.List(ctx, repo, tc.q, client.ReadOptions{})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !slices.Equal(numbers(got), tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, numbers(got), tc.want)
		}
	}
}

func TestListRejectsInvalidQueryBeforeSending(t *testing.T) {
	var hits atomic.Int32
	cl := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"changes": []forge.Change{}})
	})))

	for _, tc := range []struct {
		name string
		q    client.ListQuery
		want string
	}{
		{"unknown state", client.ListQuery{Head: "b", State: "bogus"}, `client: invalid state "bogus"`},
		{"unknown state without head", client.ListQuery{State: "OPEN"}, `client: invalid state "OPEN"`},
		{"merged needs head", client.ListQuery{State: "merged"}, `client: state "merged" needs Head`},
		{"closed needs head", client.ListQuery{State: "closed"}, `client: state "closed" needs Head`},
		{"all needs head", client.ListQuery{State: "all"}, `client: state "all" needs Head`},
	} {
		_, err := cl.List(context.Background(), repo, tc.q, client.ReadOptions{})
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.want)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("daemon got %d requests, want none for invalid queries", n)
	}

	for _, q := range []client.ListQuery{{}, {State: "open"}, {Head: "b", State: "all"}, {Head: "b", State: "open"}} {
		if _, err := cl.List(context.Background(), repo, q, client.ReadOptions{}); err != nil {
			t.Errorf("List(%+v): %v", q, err)
		}
	}
}

func TestListChecksAuthorEchoAndChanges(t *testing.T) {
	reply := func(echo string, cs ...forge.Change) *client.Client {
		return client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": cs, "author": echo})
		})))
	}
	ctx := context.Background()

	got, err := reply("Alice", chg(1, forge.StateOpen, "alice")).List(ctx, repo, client.ListQuery{Author: "ALICE"}, client.ReadOptions{})
	if err != nil || len(got) != 1 {
		t.Fatalf("case-insensitive match = %v, %v", got, err)
	}
	got, err = reply("bob", chg(1, forge.StateOpen, "Bob")).List(ctx, repo, client.ListQuery{Author: "@me"}, client.ReadOptions{})
	if err != nil || len(got) != 1 {
		t.Fatalf("@me match = %v, %v", got, err)
	}
	if _, err = reply("bob", chg(1, forge.StateOpen, "alice")).List(ctx, repo, client.ListQuery{Author: "@me"}, client.ReadOptions{}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("foreign change under @me echo: err = %v, want ErrStaleDaemon", err)
	}
	if _, err = reply("alice", chg(1, forge.StateOpen, "alice")).List(ctx, repo, client.ListQuery{Author: "bob"}, client.ReadOptions{}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("echo of another login: err = %v, want ErrStaleDaemon", err)
	}
}

func TestListAgainstRealServer(t *testing.T) {
	fake := forgetest.New()
	o := cache.DefaultOptions()
	o.Clock = clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	o.BatchWindow = 0
	c := cache.New(map[string]forge.Provider{"github/github.com": fake}, o)
	fake.SetViewer("alice")
	fake.SetChanges(repo, []forge.Change{chg(1, forge.StateOpen, "alice"), chg(2, forge.StateOpen, "bob"), chg(3, forge.StateOpen, "Alice")})
	fake.SetConversation(forge.ChangeRef{Repo: repo, Number: 3}, forge.Conversation{Comments: []forge.Comment{{ID: "c"}}})
	cl := client.New(serve(t, server.New(c, "v1")))

	got, err := cl.List(context.Background(), repo, client.ListQuery{Author: "@me", Limit: 1}, client.ReadOptions{Conversation: true})
	if err != nil || len(got) != 1 || got[0].Number != 3 || got[0].Conversation == nil || len(got[0].Conversation.Comments) != 1 {
		t.Fatalf("List = %+v, %v", got, err)
	}
}

func TestChecksRequestParams(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"changes": []forge.Change{{Number: 7}}, "author": "me"})
	}))
	cl := client.New(sock)
	ctx := context.Background()
	checks := client.ReadOptions{Checks: true}
	both := client.ReadOptions{Checks: true, Conversation: true}

	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{"list", func() error { _, err := cl.List(ctx, repo, client.ListQuery{Head: "b"}, checks); return err }, "checks"},
		{"list conversation", func() error {
			_, err := cl.List(ctx, repo, client.ListQuery{Head: "b"}, both)
			if errors.Is(err, client.ErrStaleDaemon) {
				return nil
			}
			return err
		}, "conversation,checks"},
		{"change", func() error { _, err := cl.Change(ctx, repo, 7, checks); return err }, "checks"},
		{"search", func() error { _, err := cl.Search(ctx, "github.com", "q", 0, both); return err }, "checks"},
		{"list open", func() error { _, err := cl.ListOpen(ctx, repo, checks); return err }, "checks"},
		{"by branch", func() error { _, err := cl.ByBranch(ctx, repo, "b", checks); return err }, "checks"},
	} {
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if _, q := got.get(); q.Get("include") != tc.want {
			t.Errorf("%s: include = %q, want %q", tc.name, q.Get("include"), tc.want)
		}
	}
}

func TestCommitsRequestParams(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"changes": []forge.Change{{Number: 7, Commits: []forge.Commit{{OID: "sha1"}, {OID: "sha2"}}}},
			"author":  "me",
		})
	}))
	cl := client.New(sock)
	ctx := context.Background()
	commits := client.ReadOptions{Commits: true}
	both := client.ReadOptions{Commits: true, Checks: true}

	for _, tc := range []struct {
		name string
		call func() error
		want string
	}{
		{"list", func() error { _, err := cl.List(ctx, repo, client.ListQuery{Head: "b"}, commits); return err }, "commits"},
		{"list checks", func() error { _, err := cl.List(ctx, repo, client.ListQuery{Head: "b"}, both); return err }, "checks,commits"},
		{"change", func() error { _, err := cl.Change(ctx, repo, 7, commits); return err }, "commits"},
		{"change checks", func() error { _, err := cl.Change(ctx, repo, 7, both); return err }, "checks,commits"},
		// The routes built on list never ask for commits, so they send no include
		// at all: their callers read the list without them.
		{"search", func() error { _, err := cl.Search(ctx, "github.com", "q", 0, commits); return err }, ""},
		{"list open", func() error { _, err := cl.ListOpen(ctx, repo, commits); return err }, ""},
		{"by branch", func() error { _, err := cl.ByBranch(ctx, repo, "b", commits); return err }, ""},
	} {
		if err := tc.call(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if _, q := got.get(); q.Get("include") != tc.want {
			t.Errorf("%s: include = %q, want %q", tc.name, q.Get("include"), tc.want)
		}
	}

	one, err := cl.Change(ctx, repo, 7, commits)
	if err != nil {
		t.Fatal(err)
	}
	if len(one.Commits) != 2 || one.Commits[0].OID != "sha1" || one.Commits[1].OID != "sha2" {
		t.Fatalf("Change commits = %+v", one.Commits)
	}
}

func TestCommitsGuardIsOnChangeOnly(t *testing.T) {
	ctx := context.Background()
	cl := oldDaemon(t, []forge.Change{chg(1, forge.StateOpen, "alice")})

	if _, err := cl.Change(ctx, repo, 1, client.ReadOptions{Commits: true}); !errors.Is(err, client.ErrStaleDaemon) {
		t.Errorf("Change without commits: err = %v, want ErrStaleDaemon", err)
	}
	// No commits guard on the list side: ghcompat's servable is the oracle there.
	got, err := cl.List(ctx, repo, client.ListQuery{}, client.ReadOptions{Commits: true})
	if err != nil || !slices.Equal(numbers(got), []int{1}) {
		t.Errorf("List without commits = %v, %v, want change 1 and no error", numbers(got), err)
	}
}

func TestCommitsEmptyListIsNotStale(t *testing.T) {
	c := chg(1, forge.StateOpen, "alice")
	c.Commits = []forge.Commit{}
	cl := oldDaemon(t, []forge.Change{c})

	got, err := cl.Change(context.Background(), repo, 1, client.ReadOptions{Commits: true})
	if err != nil || got.Commits == nil || len(got.Commits) != 0 {
		t.Errorf("Change = %#v, %v, want an empty non-nil commits list and no error", got.Commits, err)
	}
}

func actionsHandler(got *captured, body any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		_ = json.NewEncoder(w).Encode(body)
	})
}

func TestRefChecks(t *testing.T) {
	var got captured
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cl := client.New(serve(t, actionsHandler(&got, map[string]any{
		"ref": "main", "sha": "abc", "checks": forge.Checks{}, "fetchedAt": at,
	})))
	maxAge := time.Minute
	rc, fetched, err := cl.RefChecks(context.Background(), repo, "main", client.ReadOptions{MaxAge: &maxAge})
	if err != nil {
		t.Fatal(err)
	}
	path, q := got.get()
	if path != "/v1/ref-checks" || q.Get("repo") != "github.com/o/r" || q.Get("ref") != "main" || q.Get("max_age") != "1m0s" {
		t.Fatalf("request = %s?%v", path, q)
	}
	if rc.Repo != repo || rc.Ref != "main" || rc.SHA != "abc" || !fetched.Equal(at) {
		t.Fatalf("RefChecks = %+v, %v", rc, fetched)
	}
}

func TestRuns(t *testing.T) {
	var got captured
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cl := client.New(serve(t, actionsHandler(&got, map[string]any{
		"runs": []forge.Run{{ID: 5, Branch: "main"}}, "truncated": true, "fetchedAt": at,
	})))
	ctx := context.Background()

	rl, fetched, err := cl.Runs(ctx, repo, client.RunQuery{Branch: "main", Limit: 5}, client.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path, q := got.get()
	if path != "/v1/runs" || q.Get("repo") != "github.com/o/r" || q.Get("branch") != "main" || q.Get("limit") != "5" || q.Has("max_age") {
		t.Fatalf("request = %s?%v", path, q)
	}
	if len(rl.Runs) != 1 || rl.Runs[0].ID != 5 || !rl.Truncated || !fetched.Equal(at) {
		t.Fatalf("Runs = %+v, %v", rl, fetched)
	}

	if _, _, err := cl.Runs(ctx, repo, client.RunQuery{}, client.ReadOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, q = got.get(); q.Has("branch") || q.Has("limit") {
		t.Fatalf("zero RunQuery sent %v", q)
	}
}

func TestRun(t *testing.T) {
	var got captured
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cl := client.New(serve(t, actionsHandler(&got, map[string]any{
		"run": forge.Run{ID: 42, Status: "completed"}, "fetchedAt": at,
	})))
	maxAge := time.Duration(0)
	run, fetched, err := cl.Run(context.Background(), repo, 42, client.ReadOptions{MaxAge: &maxAge})
	if err != nil {
		t.Fatal(err)
	}
	path, q := got.get()
	if path != "/v1/run" || q.Get("repo") != "github.com/o/r" || q.Get("id") != "42" || q.Get("max_age") != "0s" {
		t.Fatalf("request = %s?%v", path, q)
	}
	if run.ID != 42 || run.Status != "completed" || !fetched.Equal(at) {
		t.Fatalf("Run = %+v, %v", run, fetched)
	}
}

func TestJob(t *testing.T) {
	var got captured
	at := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cl := client.New(serve(t, actionsHandler(&got, map[string]any{
		"job": forge.Job{ID: 9, RunnerName: "r1", Steps: []forge.JobStep{{Name: "s", Number: 1}}}, "fetchedAt": at,
	})))
	job, fetched, err := cl.Job(context.Background(), repo, 9, client.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	path, q := got.get()
	if path != "/v1/job" || q.Get("repo") != "github.com/o/r" || q.Get("id") != "9" {
		t.Fatalf("request = %s?%v", path, q)
	}
	if job.ID != 9 || job.RunnerName != "r1" || len(job.Steps) != 1 || !fetched.Equal(at) {
		t.Fatalf("Job = %+v, %v", job, fetched)
	}
}

func TestStaleDaemonOnRouteMissing(t *testing.T) {
	ctx := context.Background()
	plain := client.New(serve(t, http.NotFoundHandler()))
	calls := map[string]func() error{
		"RefChecks": func() error { _, _, err := plain.RefChecks(ctx, repo, "main", client.ReadOptions{}); return err },
		"Runs":      func() error { _, _, err := plain.Runs(ctx, repo, client.RunQuery{}, client.ReadOptions{}); return err },
		"Run":       func() error { _, _, err := plain.Run(ctx, repo, 1, client.ReadOptions{}); return err },
		"Job":       func() error { _, _, err := plain.Job(ctx, repo, 1, client.ReadOptions{}); return err },
	}
	for name, call := range calls {
		err := call()
		if !errors.Is(err, client.ErrStaleDaemon) {
			t.Errorf("%s with plain-text 404: err = %v, want ErrStaleDaemon", name, err)
		}
	}

	if _, err := plain.Change(ctx, repo, 1, client.ReadOptions{}); !errors.Is(err, client.ErrNotFound) {
		t.Errorf("Change with plain-text 404: err = %v, want ErrNotFound", err)
	}
}

func TestJSONNotFoundIsNotStale(t *testing.T) {
	ctx := context.Background()
	cl := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	})))
	calls := map[string]func() error{
		"RefChecks": func() error { _, _, err := cl.RefChecks(ctx, repo, "main", client.ReadOptions{}); return err },
		"Runs":      func() error { _, _, err := cl.Runs(ctx, repo, client.RunQuery{}, client.ReadOptions{}); return err },
		"Run":       func() error { _, _, err := cl.Run(ctx, repo, 1, client.ReadOptions{}); return err },
		"Job":       func() error { _, _, err := cl.Job(ctx, repo, 1, client.ReadOptions{}); return err },
	}
	for name, call := range calls {
		err := call()
		if !errors.Is(err, client.ErrNotFound) || errors.Is(err, client.ErrStaleDaemon) {
			t.Errorf("%s with JSON 404: err = %v, want ErrNotFound only", name, err)
		}
	}
}

func TestRoundTripActionsAgainstRealServer(t *testing.T) {
	fake := forgetest.New()
	o := cache.DefaultOptions()
	o.Clock = clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	o.BatchWindow = 0
	c := cache.New(map[string]forge.Provider{"github/github.com": fake}, o)
	fake.SetRuns(repo, []forge.Run{{ID: 3, Branch: "main"}, {ID: 2, Branch: "dev"}, {ID: 1, Branch: "main"}})
	fake.SetJob(repo, forge.Job{ID: 8, RunID: 3})
	fake.SetRefChecks(repo, "main", forge.RefChecks{Repo: repo, Ref: "main", SHA: "abc"})

	cl := client.New(serve(t, server.New(c, "v1")))
	ctx := context.Background()

	rl, fetched, err := cl.Runs(ctx, repo, client.RunQuery{Branch: "main", Limit: 1}, client.ReadOptions{})
	if err != nil || len(rl.Runs) != 1 || rl.Runs[0].ID != 3 || fetched.IsZero() {
		t.Fatalf("Runs = %+v, %v, %v", rl, fetched, err)
	}
	if _, _, err := cl.Run(ctx, repo, 3, client.ReadOptions{}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if job, _, err := cl.Job(ctx, repo, 8, client.ReadOptions{}); err != nil || job.RunID != 3 {
		t.Fatalf("Job = %+v, %v", job, err)
	}
	if rc, _, err := cl.RefChecks(ctx, repo, "main", client.ReadOptions{}); err != nil || rc.SHA != "abc" || rc.Repo != repo {
		t.Fatalf("RefChecks = %+v, %v", rc, err)
	}
	if _, _, err := cl.Run(ctx, repo, 999, client.ReadOptions{}); !errors.Is(err, client.ErrNotFound) || errors.Is(err, client.ErrStaleDaemon) {
		t.Fatalf("missing run: err = %v, want ErrNotFound only", err)
	}
}

func TestSubscribeSendsRefAndRun(t *testing.T) {
	var got captured
	sock := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.mu.Lock()
		got.path, got.query = r.URL.Path, r.URL.Query()
		got.mu.Unlock()
		w.Header().Set("X-Forged-Target", "ref")
		_ = json.NewEncoder(w).Encode(forge.ChangeEvent{Seq: 1, Type: forge.EventRefChecksCompleted, Repo: repo})
	}))
	cl := client.New(sock)
	ctx := context.Background()

	ch, err := cl.Subscribe(ctx, client.SubscribeOptions{Repo: repo, Ref: "main", Types: []forge.EventType{forge.EventRefChecksCompleted}})
	if err != nil {
		t.Fatal(err)
	}
	if ev := <-ch; ev.Type != forge.EventRefChecksCompleted {
		t.Fatalf("event = %+v", ev)
	}
	if _, q := got.get(); q.Get("ref") != "main" || q.Has("run") || q.Has("number") {
		t.Fatalf("ref request = %v", q)
	}

	if _, err := cl.Subscribe(ctx, client.SubscribeOptions{Repo: repo, RunID: 42}); err != nil {
		t.Fatal(err)
	}
	if _, q := got.get(); q.Get("run") != "42" || q.Has("ref") {
		t.Fatalf("run request = %v", q)
	}
}

func TestSubscribeOldDaemonIsStale(t *testing.T) {
	ctx := context.Background()
	stream := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(forge.ChangeEvent{Seq: 1, Type: forge.EventResync})
	})))
	for name, o := range map[string]client.SubscribeOptions{
		"Ref":   {Repo: repo, Ref: "main"},
		"RunID": {Repo: repo, RunID: 5},
	} {
		if _, err := stream.Subscribe(ctx, o); !errors.Is(err, client.ErrStaleDaemon) {
			t.Errorf("%s against headerless stream: err = %v, want ErrStaleDaemon", name, err)
		}
	}

	reject := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": `unknown event type "run.completed"`})
	})))
	for name, o := range map[string]client.SubscribeOptions{
		"Ref":      {Repo: repo, Ref: "main", Types: []forge.EventType{forge.EventRunCompleted}},
		"RunID":    {Repo: repo, RunID: 5, Types: []forge.EventType{forge.EventRunCompleted}},
		"new type": {Repo: repo, Number: 3, Types: []forge.EventType{forge.EventRunCompleted}},
	} {
		if _, err := reject.Subscribe(ctx, o); !errors.Is(err, client.ErrStaleDaemon) {
			t.Errorf("%s against rejecting daemon: err = %v, want ErrStaleDaemon", name, err)
		}
	}
}

func TestSubscribePROnOldDaemonUnchanged(t *testing.T) {
	ctx := context.Background()
	stream := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(forge.ChangeEvent{Seq: 1, Type: forge.EventStateChanged, Repo: repo, Number: 3})
	})))
	ch, err := stream.Subscribe(ctx, client.SubscribeOptions{Repo: repo, Number: 3})
	if err != nil {
		t.Fatalf("PR subscribe without header: %v", err)
	}
	if ev := <-ch; ev.Number != 3 {
		t.Fatalf("event = %+v", ev)
	}

	reject := client.New(serve(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": `unknown event type "bogus"`})
	})))
	_, err = reject.Subscribe(ctx, client.SubscribeOptions{Repo: repo, Number: 3, Types: []forge.EventType{"bogus"}})
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || errors.Is(err, client.ErrStaleDaemon) {
		t.Fatalf("err = %v, want plain 400 APIError", err)
	}
}
