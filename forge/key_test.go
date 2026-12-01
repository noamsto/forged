package forge_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/noamsto/forged/forge"
)

func TestKeyStrings(t *testing.T) {
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	tests := []struct {
		name string
		key  forge.Key
		want string
	}{
		{"repo open", forge.RepoOpen(r), "repo-open:github.com/o/r"},
		{"change", forge.ChangeKey(r, 7), "change:github.com/o/r#7"},
		{"by branch", forge.ByBranch(r, "main"), "change-by-branch:github.com/o/r@main"},
		{"query", forge.Query("github", "is:open", 5), "query:github:is:open#5"},
		{"ref checks", forge.RefChecksKey(r, "main"), "ref-checks:github.com/o/r@main"},
		{"runs", forge.RunsKey(r, "main"), "runs:github.com/o/r@main"},
		{"run", forge.RunKey(r, 42), "run:github.com/o/r#42"},
		{"job", forge.JobKey(r, 99), "job:github.com/o/r#99"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.key.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKeyIsActions(t *testing.T) {
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	actions := []forge.Key{
		forge.RefChecksKey(r, "main"),
		forge.RunsKey(r, "main"),
		forge.RunKey(r, 1),
		forge.JobKey(r, 1),
	}
	for _, k := range actions {
		if !k.IsActions() {
			t.Errorf("%s: IsActions() = false, want true", k)
		}
	}
	others := []forge.Key{
		forge.RepoOpen(r),
		forge.ChangeKey(r, 1),
		forge.ByBranch(r, "main"),
		forge.Query("github", "q", 1),
	}
	for _, k := range others {
		if k.IsActions() {
			t.Errorf("%s: IsActions() = true, want false", k)
		}
	}
}

func TestKeyJSONOmitsActionFieldsForChanges(t *testing.T) {
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	b, err := json.Marshal(forge.ChangeKey(r, 3))
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"ref"`, `"id"`} {
		if strings.Contains(string(b), field) {
			t.Errorf("ChangeKey JSON %s contains %s", b, field)
		}
	}
}
