package github

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/ghcompat"
	"github.com/noamsto/forged/internal/jsondiff"
)

// knownConversationDiffs are the paths where ghcompat knowingly differs from
// the recorded gh conversation output, each with its reason. The fixtures are
// public PR cli/cli#14815, recorded once as `gh pr view --json ...` and as the
// provider's own GraphQL queries.
var knownConversationDiffs = map[string]string{
	// The read model does not carry these, so they are omitted rather than
	// invented.
	"$.latestReviews[].includesCreatedEdit": "not in the read model",
	"$.latestReviews[].reactionGroups":      "not in the read model",
	"$.reviews[].includesCreatedEdit":       "not in the read model",
	"$.reviews[].reactionGroups":            "not in the read model",
	"$.comments[].includesCreatedEdit":      "not in the read model",
	"$.comments[].isMinimized":              "not in the read model",
	"$.comments[].minimizedReason":          "not in the read model",
	"$.comments[].reactionGroups":           "not in the read model",
	"$.comments[].viewerDidAuthor":          "depends on the caller's identity, which the shared cache does not have",
	// gh's latestReviews query does not select these and reports empty
	// strings; forged serves the real values it fetches.
	"$.latestReviews[].id":         "gh reports an empty id",
	"$.latestReviews[].commit.oid": "gh reports an empty oid",
}

// knownCommitsDiffs are the paths where ghcompat knowingly differs from gh's
// recorded commits output. There are none: gh's own query is the same
// commits(first:100)/authors(first:100) selection forged sends, so anything
// that ever differs has to be explained here before it can ship.
var knownCommitsDiffs = map[string]string{}

// diffGhReference compares forged's shaped output against gh's recorded one,
// both ways: every difference outside known fails, and every known path that
// no longer differs fails too, so a map cannot quietly go stale. known is
// per-fixture on purpose: a commits-only Shape must not be measured against
// the conversation fixture's paths.
func diffGhReference(t *testing.T, got, want any, known map[string]string) {
	t.Helper()
	seen := map[string]bool{}
	for _, m := range jsondiff.Diff("$", got, want) {
		if _, ok := known[m.Path]; !ok {
			t.Errorf("%s: %s", m.Path, m.Msg)
			continue
		}
		seen[m.Path] = true
	}
	for p := range known {
		if !seen[p] {
			t.Errorf("known diff %s no longer differs; drop it from the known diffs", p)
		}
	}
}

func TestShapeMatchesGhConversationReference(t *testing.T) {
	var wire struct {
		Change       wirePR           `json:"change"`
		Conversation wireConversation `json:"conversation"`
	}
	readJSON(t, filepath.Join("testdata", "wire_cli_14815.json"), &wire)
	var want map[string]any
	readJSON(t, filepath.Join("..", "ghcompat", "testdata", "gh_reference_conversation.json"), &want)

	change := mapChange(forge.RepoRef{Forge: "github", Host: "github.com", Owner: "cli", Name: "cli"}, wire.Change)
	conv := mapConversation(wire.Conversation)
	change.Conversation = &conv

	fields := make([]string, 0, len(want))
	for f := range want {
		fields = append(fields, f)
	}
	slices.Sort(fields)
	b, err := json.Marshal(ghcompat.Shape(change, fields))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}

	diffGhReference(t, got, want, knownConversationDiffs)
}

// TestShapeMatchesGhCommitsReference is the gh-parity oracle for the commits
// wire type: the hand-written GraphQL response for gh's own
// commits(first:100) selection maps through the provider's commits mapping and
// out through ghcompat.Shape, and has to land on gh's recorded
// `gh pr view 14815 -R cli/cli --json commits` byte-for-byte. The golden in
// ghcompat only pins forged to itself; this pins it to gh.
func TestShapeMatchesGhCommitsReference(t *testing.T) {
	var wire struct {
		Data struct {
			R0 struct {
				PR wireCommits `json:"pr14815"`
			} `json:"r0"`
		} `json:"data"`
	}
	readJSON(t, filepath.Join("testdata", "wire_cli_14815_commits.json"), &wire)
	var want map[string]any
	readJSON(t, filepath.Join("..", "ghcompat", "testdata", "gh_reference_commits.json"), &want)

	change := forge.Change{
		Number:  14815,
		Commits: mapCommits(wire.Data.R0.PR),
	}
	b, err := json.Marshal(ghcompat.Shape(change, []string{"commits"}))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}

	diffGhReference(t, got, want, knownCommitsDiffs)
}

func readJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}
