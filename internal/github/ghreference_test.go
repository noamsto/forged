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

// knownDiffs are the paths where ghcompat knowingly differs from the recorded
// gh output, each with its reason. The fixtures are public PR cli/cli#14815,
// recorded once as `gh pr view --json ...` and as the provider's own GraphQL
// queries.
var knownDiffs = map[string]string{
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

	seen := map[string]bool{}
	for _, m := range jsondiff.Diff("$", got, want) {
		if _, ok := knownDiffs[m.Path]; !ok {
			t.Errorf("%s: %s", m.Path, m.Msg)
			continue
		}
		seen[m.Path] = true
	}
	for p := range knownDiffs {
		if !seen[p] {
			t.Errorf("known diff %s no longer differs; drop it from knownDiffs", p)
		}
	}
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
