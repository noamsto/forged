package ghcompat

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseRun(t *testing.T) {
	tests := []struct {
		name string
		args string
		want RunRequest
	}{
		{"list", "run list --json status", RunRequest{Cmd: "run-list", Limit: 20, Fields: fields("status")}},
		{"list all flags", "run list -R o/r -b main -L 5 -w ci.yml -s failure -e push -u me --json status,name -q .[0] --max-age 5s",
			RunRequest{Cmd: "run-list", Repo: "o/r", Branch: "main", Limit: 5, Workflow: "ci.yml", Status: "failure", Event: "push", User: "me",
				Fields: fields("status,name"), JQ: ".[0]", MaxAge: new(5 * time.Second)}},
		{"list long flags", "run list --repo o/r --branch main --limit 7 --workflow ci --status success --event push --user me --json=status",
			RunRequest{Cmd: "run-list", Repo: "o/r", Branch: "main", Limit: 7, Workflow: "ci", Status: "success", Event: "push", User: "me", Fields: fields("status")}},
		{"list -L5", "run list -L5 --json status", RunRequest{Cmd: "run-list", Limit: 5, Fields: fields("status")}},
		{"list -L 100", "run list -L 100 --json status", RunRequest{Cmd: "run-list", Limit: 100, Fields: fields("status")}},
		{"list -s failure", "run list -s failure --json status", RunRequest{Cmd: "run-list", Status: "failure", Limit: 20, Fields: fields("status")}},
		{"list -b main", "run list -b main --json status", RunRequest{Cmd: "run-list", Branch: "main", Limit: 20, Fields: fields("status")}},
		{"list --json=a,b", "run list --json=status,url", RunRequest{Cmd: "run-list", Limit: 20, Fields: fields("status,url")}},
		{"list max-age 0", "run list --json status --max-age 0", RunRequest{Cmd: "run-list", Limit: 20, Fields: fields("status"), MaxAge: new(time.Duration(0))}},
		{"view", "run view 123 --json status", RunRequest{Cmd: "run-view", ID: 123, Fields: fields("status")}},
		{"view flags first", "run view -R o/r --json=status,name -q .name --max-age 0 123",
			RunRequest{Cmd: "run-view", ID: 123, Repo: "o/r", Fields: fields("status,name"), JQ: ".name", MaxAge: new(time.Duration(0))}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, fb := ParseRun(strings.Fields(tt.args))
			if fb != nil {
				t.Fatalf("fallback: %s", fb.Reason)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestParseRunFallback(t *testing.T) {
	for _, args := range []string{
		"run",
		"run watch 1 --json status",
		"run rerun 1",
		"run list",
		"run list --json jobs",
		"run list --json nope",
		"run list --json status --log",
		"run list --json status --web",
		"run list --json status --bogus",
		"run list --json status -L 101",
		"run list --json status -L 0",
		"run list --json status -L x",
		"run list --json status --max-age soon",
		"run list --json status extra",
		"run view 1",
		"run view 1 --json jobs",
		"run view 1 --json nope",
		"run view x --json status",
		"run view 0 --json status",
		"run view --json status",
		"run view 1 2 --json status",
		"run view 1 --json status --log",
		"run view 1 --json status --log-failed",
		"run view 1 --json status --web",
		"run view 1 --json status --exit-status",
		"run view 1 --json status --attempt 2",
		"run view 1 --json status --verbose",
		"run view 1 --json status -b main",
		"run view 1 --json status -L 5",
		"run view 1 --json status -w ci",
		"pr view 1 --json number",
	} {
		t.Run(args, func(t *testing.T) {
			if _, fb := ParseRun(strings.Fields(args)); fb == nil {
				t.Error("expected fallback")
			}
		})
	}
}

func TestParseJob(t *testing.T) {
	got, err := ParseJob(strings.Fields("job view 99 -R o/r --json=name,steps -q .name --max-age 0"))
	if err != nil {
		t.Fatal(err)
	}
	want := RunRequest{Cmd: "job-view", ID: 99, Repo: "o/r", Fields: fields("name,steps"), JQ: ".name", MaxAge: new(time.Duration(0))}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, args := range []string{
		"job", "job list", "job view --json name", "job view x --json name", "job view 1", "job view 1 --json nope",
		"job view 1 --json runnerName --bogus", "job view 1 2 --json name", "job view 1 --json name -b main",
	} {
		if _, err := ParseJob(strings.Fields(args)); err == nil {
			t.Errorf("%q: expected error", args)
		}
	}
}

func TestParseChecks(t *testing.T) {
	got, err := ParseChecks(strings.Fields("checks main -R o/r --json=rollup,sha -q .sha --max-age 0"))
	if err != nil {
		t.Fatal(err)
	}
	want := RunRequest{Cmd: "checks", Ref: "main", Repo: "o/r", Fields: fields("rollup,sha"), JQ: ".sha", MaxAge: new(time.Duration(0))}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	for _, args := range []string{
		"checks", "checks --json sha", "checks main", "checks main --json nope", "checks main --json sha --bogus",
		"checks a b --json sha", "checks main --json sha -L 5",
	} {
		if _, err := ParseChecks(strings.Fields(args)); err == nil {
			t.Errorf("%q: expected error", args)
		}
	}
}

func TestParsePrStillFallsBackOnRunFlags(t *testing.T) {
	for _, args := range []string{"pr list -b main --json number", "pr list -w x --json number", "pr view 1 --branch main --json number"} {
		if _, fb := Parse(strings.Fields(args)); fb == nil {
			t.Errorf("%q: expected fallback", args)
		}
	}
}
