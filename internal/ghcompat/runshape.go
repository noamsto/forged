package ghcompat

import (
	"errors"
	"slices"

	"github.com/noamsto/forged/forge"
)

var runFields = map[string]func(forge.Run) any{
	"attempt":            func(r forge.Run) any { return r.Attempt },
	"conclusion":         func(r forge.Run) any { return r.Conclusion },
	"createdAt":          func(r forge.Run) any { return formatTime(r.CreatedAt) },
	"databaseId":         func(r forge.Run) any { return r.ID },
	"displayTitle":       func(r forge.Run) any { return r.DisplayTitle },
	"event":              func(r forge.Run) any { return r.Event },
	"headBranch":         func(r forge.Run) any { return r.Branch },
	"headSha":            func(r forge.Run) any { return r.SHA },
	"name":               func(r forge.Run) any { return r.Name },
	"number":             func(r forge.Run) any { return r.Number },
	"startedAt":          func(r forge.Run) any { return formatTime(r.StartedAt) },
	"status":             func(r forge.Run) any { return r.Status },
	"updatedAt":          func(r forge.Run) any { return formatTime(r.UpdatedAt) },
	"url":                func(r forge.Run) any { return r.URL },
	"workflowDatabaseId": func(r forge.Run) any { return r.WorkflowID },
	"workflowName":       func(r forge.Run) any { return r.Name },
}

var jobFields = map[string]func(forge.Job) any{
	"completedAt":     func(j forge.Job) any { return formatTime(j.CompletedAt) },
	"conclusion":      func(j forge.Job) any { return j.Conclusion },
	"databaseId":      func(j forge.Job) any { return j.ID },
	"name":            func(j forge.Job) any { return j.Name },
	"startedAt":       func(j forge.Job) any { return formatTime(j.StartedAt) },
	"status":          func(j forge.Job) any { return j.Status },
	"steps":           func(j forge.Job) any { return shapeSteps(j.Steps) },
	"url":             func(j forge.Job) any { return j.URL },
	"runnerName":      func(j forge.Job) any { return j.RunnerName },
	"runnerGroupName": func(j forge.Job) any { return j.RunnerGroupName },
	"runnerId":        func(j forge.Job) any { return j.RunnerID },
	"runId":           func(j forge.Job) any { return j.RunID },
	"runAttempt":      func(j forge.Job) any { return j.RunAttempt },
	"headSha":         func(j forge.Job) any { return j.SHA },
	"labels":          func(j forge.Job) any { return nonNil(j.Labels) },
}

var checksFields = map[string]func(forge.RefChecks) any{
	"ref":               func(rc forge.RefChecks) any { return rc.Ref },
	"sha":               func(rc forge.RefChecks) any { return rc.SHA },
	"rollup":            func(rc forge.RefChecks) any { return string(rc.Checks.Rollup) },
	"truncated":         func(rc forge.RefChecks) any { return rc.Checks.Truncated },
	"statusCheckRollup": func(rc forge.RefChecks) any { return shapeRollup(rc.Checks.Runs) },
	"checkRuns":         func(rc forge.RefChecks) any { return shapeCheckRuns(rc.Checks.Runs) },
}

func shapeSteps(steps []forge.JobStep) []any {
	out := make([]any, 0, len(steps))
	for _, s := range steps {
		out = append(out, map[string]any{
			"completedAt": formatTime(s.CompletedAt),
			"conclusion":  s.Conclusion,
			"name":        s.Name,
			"number":      s.Number,
			"startedAt":   formatTime(s.StartedAt),
			"status":      s.Status,
		})
	}
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func shapeFields[T any](v T, fields []string, shapers map[string]func(T) any) map[string]any {
	out := make(map[string]any, len(fields))
	for _, f := range fields {
		if shape, ok := shapers[f]; ok {
			out[f] = shape(v)
		}
	}
	return out
}

// ShapeRun renders the requested fields of r in gh's run --json shape.
func ShapeRun(r forge.Run, fields []string) map[string]any { return shapeFields(r, fields, runFields) }

func ShapeRuns(rs []forge.Run, fields []string) []map[string]any {
	out := make([]map[string]any, 0, len(rs))
	for _, r := range rs {
		out = append(out, ShapeRun(r, fields))
	}
	return out
}

func ShapeJob(j forge.Job, fields []string) map[string]any { return shapeFields(j, fields, jobFields) }

func ShapeChecks(rc forge.RefChecks, fields []string) map[string]any {
	return shapeFields(rc, fields, checksFields)
}

// servableChecks reports why rc cannot answer fields exactly, with the wording
// servable uses for a truncated PR check list.
func servableChecks(rc forge.RefChecks, fields []string) error {
	if !rc.Checks.Truncated {
		return nil
	}
	switch {
	case slices.Contains(fields, "statusCheckRollup"):
		return errors.New("check rollup is truncated")
	case slices.Contains(fields, "checkRuns"):
		return errors.New("check runs are truncated")
	}
	return nil
}
