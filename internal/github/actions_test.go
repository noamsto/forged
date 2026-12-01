package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

func newRESTProvider(t *testing.T, mux *http.ServeMux) *Provider {
	t.Helper()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return New(Options{
		GraphQLURL: srv.URL + "/graphql",
		RESTURL:    srv.URL,
		HTTPClient: srv.Client(),
		Token:      func(context.Context) (string, error) { return "test-token", nil },
	})
}

func handleFixture(t *testing.T, mux *http.ServeMux, pattern, name string) {
	t.Helper()
	body := fixture(t, name)
	mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
}

func TestRunsMapsFixture(t *testing.T) {
	mux := http.NewServeMux()
	var rawQuery string
	body := fixture(t, "runs.json")
	mux.HandleFunc("GET /repos/acme/alpha/actions/runs", func(w http.ResponseWriter, req *http.Request) {
		rawQuery = req.URL.RawQuery
		if req.Header.Get("Accept") != "application/vnd.github+json" || req.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Errorf("headers = %v", req.Header)
		}
		_, _ = w.Write(body)
	})
	p := newRESTProvider(t, mux)

	got, err := p.Runs(context.Background(), alpha, "")
	if err != nil {
		t.Fatal(err)
	}
	if rawQuery != "per_page=100" {
		t.Errorf("query = %q, want per_page=100", rawQuery)
	}
	if !got.Truncated || len(got.Runs) != 2 {
		t.Fatalf("Truncated = %v, len = %d; want true, 2", got.Truncated, len(got.Runs))
	}
	want := forge.Run{
		ID: 30433643, Name: "CI", WorkflowID: 1234567, WorkflowPath: ".github/workflows/ci.yml@refs/heads/main",
		DisplayTitle: "Fix cache eviction", Event: "push", Status: "in_progress", Conclusion: "",
		Branch: "main", SHA: "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678", Number: 152, Attempt: 1,
		URL: "https://github.com/acme/alpha/actions/runs/30433643", Actor: "octocat",
		CreatedAt: time.Date(2026, 11, 30, 10, 15, 0, 0, time.UTC),
		StartedAt: time.Date(2026, 11, 30, 10, 15, 2, 0, time.UTC),
		UpdatedAt: time.Date(2026, 11, 30, 10, 16, 30, 0, time.UTC),
	}
	if got.Runs[0] != want {
		t.Errorf("Runs[0] = %+v, want %+v", got.Runs[0], want)
	}
	if r := got.Runs[1]; r.Status != "completed" || r.Conclusion != "success" || r.Attempt != 2 || r.ID != 30433642 {
		t.Errorf("Runs[1] = %+v", r)
	}
}

func TestRunsBranchQuery(t *testing.T) {
	mux := http.NewServeMux()
	var rawQuery string
	body := fixture(t, "runs.json")
	mux.HandleFunc("GET /repos/acme/alpha/actions/runs", func(w http.ResponseWriter, req *http.Request) {
		rawQuery = req.URL.RawQuery
		_, _ = w.Write(body)
	})
	p := newRESTProvider(t, mux)

	if _, err := p.Runs(context.Background(), alpha, "feat/x y"); err != nil {
		t.Fatal(err)
	}
	if rawQuery != "branch=feat%2Fx+y&per_page=100" {
		t.Errorf("query = %q", rawQuery)
	}
}

func TestRunNotTruncatedWhenComplete(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/alpha/actions/runs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"total_count":0,"workflow_runs":[]}`))
	})
	p := newRESTProvider(t, mux)

	got, err := p.Runs(context.Background(), alpha, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Truncated || len(got.Runs) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestRunMapsFixture(t *testing.T) {
	mux := http.NewServeMux()
	handleFixture(t, mux, "GET /repos/acme/alpha/actions/runs/30433642", "run.json")
	p := newRESTProvider(t, mux)

	got, err := p.Run(context.Background(), alpha, 30433642)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 30433642 || got.Status != "completed" || got.Conclusion != "success" || got.Branch != "feat/x" ||
		got.Number != 151 || got.Attempt != 2 || got.Actor != "octocat" || got.WorkflowID != 1234567 ||
		!got.StartedAt.Equal(time.Date(2026, 11, 30, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("Run = %+v", got)
	}
}

func TestJobQueuedMapsFixture(t *testing.T) {
	mux := http.NewServeMux()
	handleFixture(t, mux, "GET /repos/acme/alpha/actions/jobs/399444496", "job_queued.json")
	p := newRESTProvider(t, mux)

	got, err := p.Job(context.Background(), alpha, 399444496)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 399444496 || got.RunID != 30433642 || got.RunAttempt != 2 || got.Status != "queued" || got.Conclusion != "" ||
		got.RunnerID != 0 || got.RunnerName != "" || got.RunnerGroupName != "" || len(got.Steps) != 0 ||
		!got.StartedAt.Equal(time.Date(2026, 11, 30, 9, 0, 5, 0, time.UTC)) || !got.CompletedAt.IsZero() {
		t.Errorf("Job = %+v", got)
	}
}

func TestJobCompletedMapsFixture(t *testing.T) {
	mux := http.NewServeMux()
	handleFixture(t, mux, "GET /repos/acme/alpha/actions/jobs/399444497", "job.json")
	p := newRESTProvider(t, mux)

	got, err := p.Job(context.Background(), alpha, 399444497)
	if err != nil {
		t.Fatal(err)
	}
	if got.Name != "build" || got.Status != "completed" || got.Conclusion != "failure" ||
		got.SHA != "0123456789abcdef0123456789abcdef01234567" ||
		got.URL != "https://github.com/acme/alpha/actions/runs/30433642/job/399444497" ||
		got.RunnerID != 1 || got.RunnerName != "GitHub Actions 2" || got.RunnerGroupName != "GitHub Actions" ||
		len(got.Labels) != 1 || got.Labels[0] != "ubuntu-latest" ||
		!got.CompletedAt.Equal(time.Date(2026, 11, 30, 9, 34, 10, 0, time.UTC)) {
		t.Errorf("Job = %+v", got)
	}
	if len(got.Steps) != 2 {
		t.Fatalf("steps = %+v", got.Steps)
	}
	wantStep := forge.JobStep{
		Name: "Run tests", Status: "completed", Conclusion: "failure", Number: 2,
		StartedAt:   time.Date(2026, 11, 30, 9, 30, 3, 0, time.UTC),
		CompletedAt: time.Date(2026, 11, 30, 9, 34, 0, 0, time.UTC),
	}
	if got.Steps[1] != wantStep {
		t.Errorf("Steps[1] = %+v, want %+v", got.Steps[1], wantStep)
	}
}

func TestRESTNotFound(t *testing.T) {
	p := newRESTProvider(t, http.NewServeMux())
	_, err := p.Run(context.Background(), alpha, 1)
	if !errors.Is(err, forge.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

func TestRESTPrimaryRateLimit(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).Unix()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	})
	p := newRESTProvider(t, mux)

	_, err := p.Job(context.Background(), alpha, 1)
	var rl *forge.RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want RateLimitError", err)
	}
	if rl.Kind != forge.RateLimitPrimary || rl.Resource != "core" || !rl.RetryAfter.Equal(time.Unix(reset, 0)) {
		t.Errorf("rl = %+v", rl)
	}
}

func TestRESTSecondaryRateLimit(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	p := newRESTProvider(t, mux)

	before := time.Now()
	_, err := p.Runs(context.Background(), alpha, "")
	var rl *forge.RateLimitError
	if !errors.As(err, &rl) {
		t.Fatalf("err = %v, want RateLimitError", err)
	}
	if rl.Kind != forge.RateLimitSecondary || rl.RetryAfter.Before(before.Add(30*time.Second)) {
		t.Errorf("rl = %+v", rl)
	}
}

func TestRESTOtherStatusError(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	p := newRESTProvider(t, mux)

	_, err := p.Run(context.Background(), alpha, 1)
	if err == nil || errors.Is(err, forge.ErrNotFound) {
		t.Errorf("err = %v", err)
	}
}

func TestRESTUnauthorizedRereadsTokenOnce(t *testing.T) {
	var fetches, calls atomic.Int32
	body := fixture(t, "run.json")
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/alpha/actions/runs/30433642", func(w http.ResponseWriter, req *http.Request) {
		if calls.Add(1) == 1 {
			if req.Header.Get("Authorization") != "Bearer token-1" {
				t.Errorf("first Authorization = %q", req.Header.Get("Authorization"))
			}
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if req.Header.Get("Authorization") != "Bearer token-2" {
			t.Errorf("retry Authorization = %q", req.Header.Get("Authorization"))
		}
		_, _ = w.Write(body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	p := New(Options{
		RESTURL:    srv.URL,
		HTTPClient: srv.Client(),
		Token: func(context.Context) (string, error) {
			return "token-" + strconv.Itoa(int(fetches.Add(1))), nil
		},
	})

	if _, err := p.Run(context.Background(), alpha, 30433642); err != nil {
		t.Fatal(err)
	}
	if fetches.Load() != 2 || calls.Load() != 2 {
		t.Errorf("fetches = %d, calls = %d; want 2, 2", fetches.Load(), calls.Load())
	}
}

func TestRESTBudgetSeparate(t *testing.T) {
	graphqlReset := time.Now().Add(40 * time.Minute).Unix()
	restReset := time.Now().Add(20 * time.Minute).Unix()
	body := fixture(t, "run.json")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /graphql", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "3172")
		w.Header().Set("X-RateLimit-Used", "1828")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(graphqlReset, 10))
		w.Header().Set("X-RateLimit-Resource", "graphql")
		_, _ = w.Write([]byte(`{"data":{"r0":{"pr5":` + minimalPR(5) + `}}}`))
	})
	mux.HandleFunc("GET /repos/acme/alpha/actions/runs/30433642", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4990")
		w.Header().Set("X-RateLimit-Used", "10")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(restReset, 10))
		w.Header().Set("X-RateLimit-Resource", "core")
		_, _ = w.Write(body)
	})
	p := newRESTProvider(t, mux)
	if _, ok := p.RESTBudget(); ok {
		t.Fatal("RESTBudget() ok before any request")
	}

	if _, err := p.Get(context.Background(), alpha, 5); err != nil {
		t.Fatal(err)
	}
	if _, ok := p.RESTBudget(); ok {
		t.Fatal("RESTBudget() set by a GraphQL response")
	}
	if _, err := p.Run(context.Background(), alpha, 30433642); err != nil {
		t.Fatal(err)
	}

	rest, ok := p.RESTBudget()
	if !ok || rest.Resource != "core" || rest.Remaining != 4990 || rest.Used != 10 || !rest.Reset.Equal(time.Unix(restReset, 0)) {
		t.Errorf("RESTBudget = %+v, %v", rest, ok)
	}
	gql, ok := p.Budget()
	if !ok || gql.Resource != "graphql" || gql.Remaining != 3172 || !gql.Reset.Equal(time.Unix(graphqlReset, 0)) {
		t.Errorf("Budget = %+v, %v", gql, ok)
	}
}
