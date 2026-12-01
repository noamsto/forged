package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/forged/client"
	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/forgetest"
)

func TestMainBasics(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want int
	}{
		{"no args", nil, 2},
		{"empty args", []string{}, 2},
		{"bogus", []string{"bogus"}, 2},
		{"version", []string{"version"}, 0},
		{"help", []string{"help"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Main(tc.args); got != tc.want {
				t.Fatalf("Main(%v) = %d, want %d", tc.args, got, tc.want)
			}
		})
	}
}

func TestUsageListsSubcommands(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if got := run(nil, &stdout, &stderr); got != 2 {
		t.Fatalf("exit = %d, want 2", got)
	}
	for _, sub := range []string{"serve", "pr", "invalidate", "watch", "hooks", "status", "version", "help"} {
		if !strings.Contains(stderr.String(), sub) {
			t.Errorf("usage missing %q: %s", sub, stderr.String())
		}
	}
}

type daemon struct {
	sock, state string
	fake        *forgetest.Fake
	cancel      context.CancelFunc
	done        chan int
	stderr      *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// startDaemon runs `serve` against a fake provider holding github.com/o/r#5.
func startDaemon(t *testing.T) *daemon {
	t.Helper()
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("FORGED_SOCKET", sock)

	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	fake := forgetest.New()
	fake.SetChanges(repo, []forge.Change{{Repo: repo, Number: 5, State: forge.StateOpen, Title: "t"}})

	ctx, cancel := context.WithCancel(context.Background())
	oldProviders, oldParent := newProviders, serveParent
	newProviders = func() map[string]forge.Provider { return map[string]forge.Provider{"github/github.com": fake} }
	serveParent = ctx
	t.Cleanup(func() { newProviders, serveParent = oldProviders, oldParent })

	d := &daemon{sock: sock, state: state, fake: fake, cancel: cancel, done: make(chan int, 1), stderr: &syncBuffer{}}
	go func() { d.done <- run([]string{"serve", "--socket", sock}, &bytes.Buffer{}, d.stderr) }()
	t.Cleanup(cancel)

	cl := client.New(sock)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := cl.Status(context.Background()); err == nil {
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not come up; stderr: %s", d.stderr)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (d *daemon) stop(t *testing.T) int {
	t.Helper()
	d.cancel()
	select {
	case code := <-d.done:
		return code
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return after cancel")
		return -1
	}
}

func TestServeLifecycle(t *testing.T) {
	d := startDaemon(t)
	if !strings.Contains(d.stderr.String(), d.sock) {
		t.Errorf("stderr does not name the socket %s: %s", d.sock, d.stderr)
	}
	if code := d.stop(t); code != 0 {
		t.Fatalf("serve exit = %d; stderr: %s", code, d.stderr)
	}
	if _, err := os.Stat(filepath.Join(d.state, "forged", "snapshot.json")); err != nil {
		t.Errorf("snapshot not written: %v", err)
	}
	if _, err := os.Stat(d.sock); !os.IsNotExist(err) {
		t.Errorf("socket file still present: %v", err)
	}
}

func TestInvalidate(t *testing.T) {
	d := startDaemon(t)
	for _, tc := range []struct {
		name   string
		arg    string
		method string
		want   int
	}{
		{"change", "github.com/o/r#5", "GetMany", 0},
		{"change without host", "o/r#5", "GetMany", 0},
		{"repo", "github.com/o/r", "ListOpen", 0},
		{"bare owner", "o", "", 2},
		{"bad number", "github.com/o/r#x", "", 2},
		{"missing arg", "", "", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"invalidate"}
			if tc.arg != "" {
				args = append(args, tc.arg)
			}
			var stdout, stderr bytes.Buffer
			before := d.fake.Calls(tc.method)
			if got := run(args, &stdout, &stderr); got != tc.want {
				t.Fatalf("exit = %d, want %d; stderr: %s", got, tc.want, &stderr)
			}
			if tc.want == 2 {
				if !strings.Contains(stderr.String(), "usage") {
					t.Errorf("no usage on stderr: %s", &stderr)
				}
				return
			}
			if got := d.fake.Calls(tc.method); got != before+1 {
				t.Errorf("%s calls = %d, want %d", tc.method, got, before+1)
			}
		})
	}
	if code := d.stop(t); code != 0 {
		t.Fatalf("serve exit = %d", code)
	}
}

func TestStatus(t *testing.T) {
	d := startDaemon(t)
	var stdout, stderr bytes.Buffer
	if got := run([]string{"status"}, &stdout, &stderr); got != 0 {
		t.Fatalf("exit = %d; stderr: %s", got, &stderr)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, &stdout)
	}
	if _, ok := out["version"]; !ok {
		t.Errorf("no version key: %s", &stdout)
	}
	d.stop(t)
}

func TestClientCommandsWithoutDaemon(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("FORGED_SOCKET", filepath.Join(dir, "none.sock"))
	for _, args := range [][]string{{"status"}, {"invalidate", "o/r#1"}} {
		var stdout, stderr bytes.Buffer
		if got := run(args, &stdout, &stderr); got != 1 {
			t.Errorf("run(%v) = %d, want 1", args, got)
		}
	}
}

// startWatch runs `watch args…` against the current daemon and returns a stop
// func that cancels it and yields the exit code.
func startWatch(t *testing.T, args ...string) (out, errBuf *syncBuffer, stop func() int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	old := watchParent
	watchParent = ctx
	t.Cleanup(func() { watchParent = old })
	out, errBuf = &syncBuffer{}, &syncBuffer{}
	done := make(chan int, 1)
	go func() { done <- run(append([]string{"watch"}, args...), out, errBuf) }()
	t.Cleanup(cancel)
	return out, errBuf, func() int {
		t.Helper()
		cancel()
		select {
		case code := <-done:
			return code
		case <-time.After(10 * time.Second):
			t.Fatal("watch did not return after cancel")
			return -1
		}
	}
}

// driveUntil flips the checks rollup of every change in the fake and
// invalidates until done reports true.
func driveUntil(t *testing.T, d *daemon, done func() bool, numbers ...int) {
	t.Helper()
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	cl := client.New(d.sock)
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; !done(); i++ {
		if time.Now().After(deadline) {
			t.Fatalf("watch output never satisfied the test; stderr: %s", d.stderr)
		}
		rollup := forge.RollupPass
		if i%2 == 1 {
			rollup = forge.RollupFail
		}
		var cs []forge.Change
		for _, n := range numbers {
			c := forge.Change{Repo: repo, Number: n, State: forge.StateOpen, Title: "t"}
			c.Checks.Rollup = rollup
			cs = append(cs, c)
		}
		d.fake.SetChanges(repo, cs)
		if err := cl.Invalidate(context.Background(), forge.RepoOpen(repo)); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func decodeEvents(t *testing.T, out *syncBuffer) []forge.ChangeEvent {
	t.Helper()
	var evs []forge.ChangeEvent
	for line := range strings.SplitSeq(strings.TrimSpace(out.String()), "\n") {
		var ev forge.ChangeEvent
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("not a JSON line %q: %v", line, err)
		}
		evs = append(evs, ev)
	}
	return evs
}

func baseline(t *testing.T, d *daemon, repo forge.RepoRef, numbers ...int) {
	t.Helper()
	var cs []forge.Change
	for _, n := range numbers {
		cs = append(cs, forge.Change{Repo: repo, Number: n, State: forge.StateOpen, Title: "t"})
	}
	d.fake.SetChanges(repo, cs)
	if err := client.New(d.sock).Invalidate(context.Background(), forge.RepoOpen(repo)); err != nil {
		t.Fatal(err)
	}
}

func TestWatchFiltersByPRAndType(t *testing.T) {
	d := startDaemon(t)
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	baseline(t, d, repo, 5, 6)
	out, errBuf, stop := startWatch(t, "-R", "o/r", "--pr", "5", "--event", "checks.completed")
	driveUntil(t, d, func() bool { return out.String() != "" }, 5, 6)
	if code := stop(); code != 0 {
		t.Fatalf("exit = %d; stderr: %s", code, errBuf)
	}
	for _, ev := range decodeEvents(t, out) {
		if ev.Number != 5 || ev.Type != forge.EventChecksCompleted {
			t.Errorf("unexpected event %+v", ev)
		}
	}
	d.stop(t)
}

func TestWatchRepoWideIncludesOtherNumbers(t *testing.T) {
	d := startDaemon(t)
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	baseline(t, d, repo, 5, 6)
	out, errBuf, stop := startWatch(t, "--repo", "o/r")
	driveUntil(t, d, func() bool {
		seen := map[int]bool{}
		if out.String() != "" {
			for _, ev := range decodeEvents(t, out) {
				seen[ev.Number] = true
			}
		}
		return seen[5] && seen[6]
	}, 5, 6)
	if code := stop(); code != 0 {
		t.Fatalf("exit = %d; stderr: %s", code, errBuf)
	}
	d.stop(t)
}

func TestWatchUsageErrors(t *testing.T) {
	d := startDaemon(t)
	t.Setenv("GH_REPO", "")
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"unknown event", []string{"watch", "-R", "o/r", "--event", "bogus"}},
		{"resync is not filterable", []string{"watch", "-R", "o/r", "--event", "resync"}},
		{"no repo", []string{"watch"}},
		{"bad repo", []string{"watch", "-R", "justowner"}},
		{"extra arg", []string{"watch", "-R", "o/r", "x"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(tc.args, &stdout, &stderr); got != 2 {
				t.Fatalf("exit = %d, want 2; stderr: %s", got, &stderr)
			}
		})
	}
	d.stop(t)
}

func TestWatchWithoutDaemonOrHost(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("FORGED_SOCKET", filepath.Join(dir, "none.sock"))
	var stdout, stderr bytes.Buffer
	if got := run([]string{"watch", "-R", "o/r"}, &stdout, &stderr); got != 1 {
		t.Fatalf("daemon down: exit = %d, want 1", got)
	}

	d := startDaemon(t)
	stdout.Reset()
	stderr.Reset()
	if got := run([]string{"watch", "-R", "gitlab.com/o/r"}, &stdout, &stderr); got != 1 {
		t.Fatalf("unsupported host: exit = %d, want 1; stderr: %s", got, &stderr)
	}
	d.stop(t)
}

func TestWatchStreamEnded(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("FORGED_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var gotSince string
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSince = r.URL.Query().Get("since")
		_ = json.NewEncoder(w).Encode(forge.ChangeEvent{Seq: 42, Type: forge.EventStateChanged})
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var stdout, stderr bytes.Buffer
	if got := run([]string{"watch", "-R", "o/r", "--since", "0"}, &stdout, &stderr); got != 1 {
		t.Fatalf("exit = %d, want 1; stderr: %s", got, &stderr)
	}
	if !strings.Contains(stderr.String(), "stream ended after seq 42; reconnect with --since 42") {
		t.Errorf("stderr = %q", &stderr)
	}
	if gotSince != "0" {
		t.Errorf("since = %q, want 0", gotSince)
	}
	if evs := decodeEvents(t, &syncBuffer{b: stdout}); len(evs) != 1 || evs[0].Seq != 42 {
		t.Errorf("stdout = %q", &stdout)
	}
}

func TestServeShutdownEndsOpenWatch(t *testing.T) {
	d := startDaemon(t)
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := client.New(d.sock).Subscribe(ctx, client.SubscribeOptions{Repo: repo}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if code := d.stop(t); code != 0 {
		t.Fatalf("serve exit = %d; stderr: %s", code, d.stderr)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("shutdown took %v with an open watch, want well under %v", took, shutdownTimeout)
	}
}

func TestServeShutdownLetsInFlightChangeFinish(t *testing.T) {
	d := startDaemon(t)
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	d.fake.Gate()
	maxAge := time.Duration(0)
	type result struct {
		c   forge.Change
		err error
	}
	res := make(chan result, 1)
	go func() {
		c, err := client.New(d.sock).Change(context.Background(), repo, 5, client.ReadOptions{MaxAge: &maxAge})
		res <- result{c, err}
	}()
	select {
	case <-d.fake.Entered():
	case <-time.After(5 * time.Second):
		t.Fatal("upstream fetch never started")
	}

	d.cancel()
	time.Sleep(200 * time.Millisecond)
	d.fake.Release()

	select {
	case r := <-res:
		if r.err != nil || r.c.Number != 5 {
			t.Fatalf("in-flight change = %+v, %v; want it to finish during shutdown", r.c, r.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight change never returned")
	}
	if code := d.stop(t); code != 0 {
		t.Fatalf("serve exit = %d; stderr: %s", code, d.stderr)
	}
}

func TestWatchEndedWithoutEventsHint(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("FORGED_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var stdout, stderr bytes.Buffer
	if got := run([]string{"watch", "-R", "o/r"}, &stdout, &stderr); got != 1 {
		t.Fatalf("exit = %d, want 1", got)
	}
	if strings.Contains(stderr.String(), "--since") {
		t.Errorf("no events and no --since, but stderr hints a resume point: %q", &stderr)
	}

	stderr.Reset()
	if got := run([]string{"watch", "-R", "o/r", "--since", "7"}, &stdout, &stderr); got != 1 {
		t.Fatalf("exit = %d, want 1", got)
	}
	if !strings.Contains(stderr.String(), "reconnect with --since 7") {
		t.Errorf("stderr = %q, want resume from --since 7", &stderr)
	}
}

func TestStatusShowsPausedUntil(t *testing.T) {
	d := startDaemon(t)
	until := time.Now().Add(time.Hour).Truncate(time.Second)
	d.fake.SetError("GetMany", &forge.RateLimitError{RetryAfter: until})
	repo := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	if _, err := client.New(d.sock).Change(context.Background(), repo, 5, client.ReadOptions{}); err == nil {
		t.Fatal("Change succeeded, want a rate-limit error")
	}

	var stdout, stderr bytes.Buffer
	if got := run([]string{"status"}, &stdout, &stderr); got != 0 {
		t.Fatalf("exit = %d; stderr: %s", got, &stderr)
	}
	var out struct {
		Stats struct {
			PausedUntil   map[string]time.Time `json:"PausedUntil"`
			LastRateLimit map[string]struct {
				Method string
				Until  time.Time
			} `json:"LastRateLimit"`
		} `json:"stats"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, &stdout)
	}
	if got := out.Stats.PausedUntil["github/github.com"]; !got.Equal(until) {
		t.Fatalf("PausedUntil = %v, want %v\n%s", got, until, &stdout)
	}
	last := out.Stats.LastRateLimit["github/github.com"]
	if last.Method != "GetMany" || !last.Until.Equal(until) {
		t.Fatalf("LastRateLimit = %+v, want Method GetMany until %v\n%s", last, until, &stdout)
	}
	d.stop(t)
}

func TestParseKeys(t *testing.T) {
	repo, err := forge.ParseRepo("o/r")
	if err != nil {
		t.Fatal(err)
	}
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		in   string
		want []forge.Key
	}{
		{"o/r", []forge.Key{forge.RepoOpen(repo)}},
		{"o/r#3", []forge.Key{forge.ChangeKey(repo, 3)}},
		{"o/r@main", []forge.Key{forge.RefChecksKey(repo, "main"), forge.RunsKey(repo, "main")}},
		{"o/r@refs/heads/main", []forge.Key{forge.RefChecksKey(repo, "refs/heads/main"), forge.RunsKey(repo, "main")}},
		{"o/r@HEAD", []forge.Key{forge.RefChecksKey(repo, "HEAD")}},
		{"o/r@" + sha, []forge.Key{forge.RefChecksKey(repo, sha)}},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := parseKeys(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("parseKeys(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
	for _, in := range []string{"o/r@", "o/r@refs/heads/", "o/r@refs/tags/", "o/r#0", "o/r#x", "justowner@main"} {
		if _, err := parseKeys(in); err == nil {
			t.Errorf("parseKeys(%q) succeeded, want error", in)
		}
	}
}

func TestWatchTargetUsageErrors(t *testing.T) {
	t.Setenv("GH_REPO", "")
	t.Chdir(t.TempDir())
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"pr and ref", []string{"watch", "-R", "o/r", "--pr", "1", "--ref", "main"}},
		{"pr and run", []string{"watch", "-R", "o/r", "--pr", "1", "--run", "5"}},
		{"ref and run", []string{"watch", "-R", "o/r", "--ref", "main", "--run", "5"}},
		{"run zero", []string{"watch", "-R", "o/r", "--run", "0"}},
		{"run negative", []string{"watch", "-R", "o/r", "--run", "-3"}},
		{"run created on run target", []string{"watch", "-R", "o/r", "--run", "5", "--event", "run.created"}},
		{"pr event on run target", []string{"watch", "-R", "o/r", "--run", "5", "--event", "checks.completed"}},
		{"pr event on ref target", []string{"watch", "-R", "o/r", "--ref", "main", "--event", "state_changed"}},
		{"ref event on pr target", []string{"watch", "-R", "o/r", "--pr", "1", "--event", "ref_checks.completed"}},
		{"run event on repo-wide", []string{"watch", "-R", "o/r", "--event", "run.completed"}},
		{"ref empty after prefix", []string{"watch", "-R", "o/r", "--ref", "refs/heads/"}},
		{"ref tags prefix only", []string{"watch", "-R", "o/r", "--ref", "refs/tags/"}},
		{"run events on HEAD", []string{"watch", "-R", "o/r", "--ref", "HEAD", "--event", "run.created,run.completed"}},
		{"run events on sha", []string{"watch", "-R", "o/r", "--ref", strings.Repeat("a", 40), "--event", "run.completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if got := run(tc.args, &stdout, &stderr); got != 2 {
				t.Fatalf("exit = %d, want 2; stderr: %s", got, &stderr)
			}
		})
	}
}

func TestWatchTargetOptions(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("FORGED_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var queries []url.Values
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.Query())
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(forge.ChangeEvent{Seq: 1, Type: forge.EventRunCompleted})
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	for _, args := range [][]string{
		{"watch", "-R", "o/r", "--ref", "refs/heads/main", "--event", "run.completed"},
		{"watch", "-R", "o/r", "--run", "5"},
	} {
		var stdout, stderr bytes.Buffer
		if got := run(args, &stdout, &stderr); got != 1 {
			t.Fatalf("%v: exit = %d, want 1; stderr: %s", args, got, &stderr)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(queries) != 2 {
		t.Fatalf("got %d requests, want 2", len(queries))
	}
	if q := queries[0]; q.Get("ref") != "refs/heads/main" || q.Get("run") != "" || q.Get("types") != "run.completed" {
		t.Errorf("ref query = %v", q)
	}
	if q := queries[1]; q.Get("run") != "5" || q.Get("ref") != "" {
		t.Errorf("run query = %v", q)
	}
}

func TestInvalidateRefKeys(t *testing.T) {
	dir, err := os.MkdirTemp("", "fc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s.sock")
	t.Setenv("FORGED_SOCKET", sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []forge.Kind
	var old bool
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Key forge.Key }
		_ = json.NewDecoder(r.Body).Decode(&body)
		kinds = append(kinds, body.Key.Kind)
		if old && body.Key.Kind != forge.KindRepoOpen && body.Key.Kind != forge.KindChange {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": `unknown key kind "ref_checks"`})
		}
	}), ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	var stdout, stderr bytes.Buffer
	if got := run([]string{"invalidate", "o/r@main"}, &stdout, &stderr); got != 0 {
		t.Fatalf("exit = %d, want 0; stderr: %s", got, &stderr)
	}
	if want := []forge.Kind{forge.KindRefChecks, forge.KindRuns}; !slices.Equal(kinds, want) {
		t.Errorf("invalidated kinds = %v, want %v", kinds, want)
	}

	old, stderr = true, bytes.Buffer{}
	if got := run([]string{"invalidate", "o/r@main"}, &stdout, &stderr); got != 1 {
		t.Fatalf("old daemon: exit = %d, want 1; stderr: %s", got, &stderr)
	}
	if !strings.Contains(stderr.String(), "forged: daemon is older than this client; restart it") {
		t.Errorf("stderr = %q", &stderr)
	}
}
