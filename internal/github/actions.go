package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/noamsto/forged/forge"
)

// getJSON GETs a REST path and decodes the 200 body into out.
func (p *Provider) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.restURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := p.client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	p.noteRESTBudget(resp.Header)
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxClassifyBody))
		if rl := rateLimitError(resp, body); rl != nil {
			return fmt.Errorf("rest %s: %w", path, rl)
		}
		if resp.StatusCode == http.StatusNotFound {
			return fmt.Errorf("rest %s: %w", path, forge.ErrNotFound)
		}
		return fmt.Errorf("rest %s: %s", path, resp.Status)
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("rest %s: parse response: %w", path, err)
	}
	return nil
}

func repoPath(r forge.RepoRef) string {
	return "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name)
}

type wireRun struct {
	ID           int64                  `json:"id"`
	Name         string                 `json:"name"`
	WorkflowID   int64                  `json:"workflow_id"`
	Path         string                 `json:"path"`
	DisplayTitle string                 `json:"display_title"`
	Event        string                 `json:"event"`
	Status       string                 `json:"status"`
	Conclusion   *string                `json:"conclusion"`
	HeadBranch   string                 `json:"head_branch"`
	HeadSHA      string                 `json:"head_sha"`
	RunNumber    int                    `json:"run_number"`
	RunAttempt   int                    `json:"run_attempt"`
	HTMLURL      string                 `json:"html_url"`
	Actor        struct{ Login string } `json:"actor"`
	CreatedAt    time.Time              `json:"created_at"`
	RunStartedAt time.Time              `json:"run_started_at"`
	UpdatedAt    time.Time              `json:"updated_at"`
}

func (w wireRun) run() forge.Run {
	return forge.Run{
		ID: w.ID, Name: w.Name, WorkflowID: w.WorkflowID, WorkflowPath: w.Path,
		DisplayTitle: w.DisplayTitle, Event: w.Event, Status: w.Status, Conclusion: deref(w.Conclusion),
		Branch: w.HeadBranch, SHA: w.HeadSHA, Number: w.RunNumber, Attempt: w.RunAttempt,
		URL: w.HTMLURL, Actor: w.Actor.Login,
		CreatedAt: w.CreatedAt, StartedAt: w.RunStartedAt, UpdatedAt: w.UpdatedAt,
	}
}

type wireStep struct {
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Conclusion  *string   `json:"conclusion"`
	Number      int       `json:"number"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
}

type wireJob struct {
	ID              int64      `json:"id"`
	RunID           int64      `json:"run_id"`
	RunAttempt      int        `json:"run_attempt"`
	Name            string     `json:"name"`
	Status          string     `json:"status"`
	Conclusion      *string    `json:"conclusion"`
	HeadSHA         string     `json:"head_sha"`
	HTMLURL         string     `json:"html_url"`
	RunnerID        int64      `json:"runner_id"`
	RunnerName      *string    `json:"runner_name"`
	RunnerGroupName *string    `json:"runner_group_name"`
	Labels          []string   `json:"labels"`
	CreatedAt       time.Time  `json:"created_at"`
	StartedAt       time.Time  `json:"started_at"`
	CompletedAt     time.Time  `json:"completed_at"`
	Steps           []wireStep `json:"steps"`
}

func (w wireJob) job() forge.Job {
	steps := make([]forge.JobStep, len(w.Steps))
	for i, s := range w.Steps {
		steps[i] = forge.JobStep{
			Name: s.Name, Status: s.Status, Conclusion: deref(s.Conclusion), Number: s.Number,
			StartedAt: s.StartedAt, CompletedAt: s.CompletedAt,
		}
	}
	return forge.Job{
		ID: w.ID, RunID: w.RunID, RunAttempt: w.RunAttempt, Name: w.Name, Status: w.Status,
		Conclusion: deref(w.Conclusion), SHA: w.HeadSHA, URL: w.HTMLURL,
		RunnerID: w.RunnerID, RunnerName: deref(w.RunnerName), RunnerGroupName: deref(w.RunnerGroupName),
		Labels: w.Labels, CreatedAt: w.CreatedAt, StartedAt: w.StartedAt, CompletedAt: w.CompletedAt,
		Steps: steps,
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func (p *Provider) Runs(ctx context.Context, r forge.RepoRef, branch string) (forge.RunList, error) {
	q := url.Values{"per_page": {"100"}}
	if branch != "" {
		q.Set("branch", branch)
	}
	var wire struct {
		TotalCount   int       `json:"total_count"`
		WorkflowRuns []wireRun `json:"workflow_runs"`
	}
	if err := p.getJSON(ctx, repoPath(r)+"/actions/runs?"+q.Encode(), &wire); err != nil {
		return forge.RunList{}, err
	}
	runs := make([]forge.Run, len(wire.WorkflowRuns))
	for i, w := range wire.WorkflowRuns {
		runs[i] = w.run()
	}
	return forge.RunList{Runs: runs, Truncated: wire.TotalCount > len(runs)}, nil
}

func (p *Provider) Run(ctx context.Context, r forge.RepoRef, id int64) (forge.Run, error) {
	var wire wireRun
	if err := p.getJSON(ctx, fmt.Sprintf("%s/actions/runs/%d", repoPath(r), id), &wire); err != nil {
		return forge.Run{}, err
	}
	return wire.run(), nil
}

func (p *Provider) Job(ctx context.Context, r forge.RepoRef, id int64) (forge.Job, error) {
	var wire wireJob
	if err := p.getJSON(ctx, fmt.Sprintf("%s/actions/jobs/%d", repoPath(r), id), &wire); err != nil {
		return forge.Job{}, err
	}
	return wire.job(), nil
}
