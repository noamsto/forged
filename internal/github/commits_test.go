package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
)

// emptyCommits answers a pr<N> alias with gh's commits connection carrying no
// nodes.
const emptyCommits = `{"commits":{"nodes":[]}}`

// emptyCommitsResponse answers a single-repo batch with an empty commit list
// for every pr<N> alias.
func emptyCommitsResponse(w http.ResponseWriter, req gqlRequest, _ int) {
	var prs []string
	for _, m := range prAlias.FindAllStringSubmatch(req.Query, -1) {
		prs = append(prs, fmt.Sprintf(`"pr%s":%s`, m[1], emptyCommits))
	}
	_, _ = fmt.Fprintf(w, `{"data":{"r0":{%s}}}`, strings.Join(prs, ","))
}

// commitsFixtureRef is the ref the hand-written wire fixture answers: the
// pr14815 alias under the single r0 repository block.
var commitsFixtureRef = forge.ChangeRef{Repo: alpha, Number: 14815}

func TestCommitsMapsFixtureInOnePost(t *testing.T) {
	p, fake := newProvider(t, serveFixture("wire_cli_14815_commits.json", t))

	got, err := p.Commits(context.Background(), []forge.ChangeRef{commitsFixtureRef})
	if err != nil {
		t.Fatal(err)
	}

	posts := fake.posts()
	if len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1", len(posts))
	}
	for _, want := range []string{
		"pr14815:pullRequest(number:14815)",
		`commits(first:100){nodes{commit{oid messageHeadline messageBody committedDate authoredDate authors(first:100){nodes{name email user{id login}}}}}}`,
	} {
		if !strings.Contains(posts[0].Query, want) {
			t.Errorf("query missing %q:\n%s", want, posts[0].Query)
		}
	}

	res := got[commitsFixtureRef]
	if res.Err != nil {
		t.Fatalf("err = %v, want nil", res.Err)
	}
	want := []forge.Commit{
		{
			OID:             "29013b709fc074e90edbca22f58c82fafe10f73c",
			MessageHeadline: "fix(gh auth status): explain expired expiring tokens with --no-refresh",
			MessageBody: "With --no-refresh, an expiring token past its expiry fails the scope check and was reported as invalid, " +
				"with a hint to run gh auth refresh. Report it as expired instead, show its expiry details, and hint at running " +
				"gh auth status without --no-refresh, or gh auth login if the refresh token has also expired.\n\n" +
				"Fixes #14814\n\n" +
				"Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>\n" +
				"Copilot-Session: ac178b5a-5b62-49bd-9e83-4796c7ddec46",
			CommittedDate: time.Date(2026, 10, 24, 18, 48, 43, 0, time.UTC),
			AuthoredDate:  time.Date(2026, 10, 24, 18, 48, 43, 0, time.UTC),
			Authors: []forge.CommitAuthor{
				{ID: "MDQ6VXNlcjM2NzI4OTMx", Login: "babakks", Name: "Babak K. Shandiz", Email: "babakks@github.com"},
				{ID: "BOT_kgDODVMyew", Login: "Copilot", Name: "Copilot", Email: "223556219+Copilot@users.noreply.github.com"},
			},
		},
		{
			OID:             "ab3efc24f8e74f7588f06d0d368d31279166950d",
			MessageHeadline: "fix(gh auth status): only diagnose token expiry after HTTP 401",
			MessageBody: "Unrelated failures such as HTTP 503 or non-timeout transport errors do not\n" +
				"indicate the token was rejected, so they keep the generic error output\n" +
				"instead of the expiry-specific refresh or login hint.\n\n" +
				"Co-authored-by: Copilot <223556219+Copilot@users.noreply.github.com>\n" +
				"Copilot-Session: ac178b5a-5b62-49bd-9e83-4796c7ddec46",
			CommittedDate: time.Date(2026, 10, 24, 20, 5, 9, 0, time.UTC),
			AuthoredDate:  time.Date(2026, 10, 24, 20, 5, 9, 0, time.UTC),
			Authors: []forge.CommitAuthor{
				{ID: "MDQ6VXNlcjM2NzI4OTMx", Login: "babakks", Name: "Babak K. Shandiz", Email: "babakks@github.com"},
				{ID: "BOT_kgDODVMyew", Login: "Copilot", Name: "Copilot", Email: "223556219+Copilot@users.noreply.github.com"},
			},
		},
	}
	if len(res.Commits) != len(want) {
		t.Fatalf("commits = %d, want %d:\n%+v", len(res.Commits), len(want), res.Commits)
	}
	for i := range want {
		if got, w := res.Commits[i], want[i]; !commitsEqual(got, w) {
			t.Errorf("commit %d =\n%+v\nwant\n%+v", i, got, w)
		}
	}
}

func commitsEqual(a, b forge.Commit) bool {
	if a.OID != b.OID || a.MessageHeadline != b.MessageHeadline || a.MessageBody != b.MessageBody ||
		!a.CommittedDate.Equal(b.CommittedDate) || !a.AuthoredDate.Equal(b.AuthoredDate) ||
		len(a.Authors) != len(b.Authors) {
		return false
	}
	for i := range a.Authors {
		if a.Authors[i] != b.Authors[i] {
			return false
		}
	}
	return true
}

// TestCommitsAuthorWithoutUser pins the flattening: GitHub reports a commit
// author it cannot match to an account with a null user, and forged keeps the
// name and email with an empty ID and login.
func TestCommitsAuthorWithoutUser(t *testing.T) {
	resp := `{
		"data": {"r0": {"pr5": {"commits": {"nodes": [{"commit": {
			"oid": "3333333333333333333333333333333333333333",
			"messageHeadline": "tune the batch", "messageBody": "",
			"committedDate": "2024-05-01T10:00:00Z", "authoredDate": "2024-04-30T22:15:00Z",
			"authors": {"nodes": [{"name": "Ada Lovelace", "email": "ada@example.com", "user": null}]}
		}}]}}}}
	}`
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
	ref := forge.ChangeRef{Repo: alpha, Number: 5}

	got, err := p.Commits(context.Background(), []forge.ChangeRef{ref})
	if err != nil || got[ref].Err != nil {
		t.Fatalf("err = %v, ref err = %v", err, got[ref].Err)
	}
	want := []forge.CommitAuthor{{Name: "Ada Lovelace", Email: "ada@example.com"}}
	if commits := got[ref].Commits; len(commits) != 1 {
		t.Fatalf("commits = %d, want 1:\n%+v", len(commits), commits)
	}
	if authors := got[ref].Commits[0].Authors; len(authors) != 1 || authors[0] != want[0] {
		t.Errorf("authors = %+v, want %+v", authors, want)
	}
}

// TestCommitsServesEveryNodeTheResponseCarries pins where the 100-commit bound
// lives: it is GitHub's `first: 100`, written into the query, not a limit
// forged applies. A response carrying more nodes than that — a fixture can, a
// live query cannot — maps through whole and in GitHub's order, so forged
// drops nothing, reorders nothing and needs no truncation flag.
func TestCommitsServesEveryNodeTheResponseCarries(t *testing.T) {
	const nodes = 101
	var b strings.Builder
	b.WriteString(`{"data":{"r0":{"pr7":{"commits":{"nodes":[`)
	for i := range nodes {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"commit":{"oid":"%040d","messageHeadline":"commit %d","messageBody":"",`+
			`"committedDate":"2024-05-01T10:00:00Z","authoredDate":"2024-04-30T22:15:00Z",`+
			`"authors":{"nodes":[{"name":"Ada Lovelace","email":"ada@example.com","user":{"id":"U1","login":"ada"}}]}}}`, i, i)
	}
	b.WriteString(`]}}}}}`)

	p, fake := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(b.String())) })
	ref := forge.ChangeRef{Repo: alpha, Number: 7}

	got, err := p.Commits(context.Background(), []forge.ChangeRef{ref})
	if err != nil || got[ref].Err != nil {
		t.Fatalf("err = %v, ref err = %v", err, got[ref].Err)
	}
	// The bound is in the query, and the query is the one gh sends.
	if posts := fake.posts(); len(posts) != 1 || !strings.Contains(posts[0].Query, commitsFields) {
		t.Fatalf("posts = %+v, want one request selecting %s", posts, commitsFields)
	}
	if commits := got[ref].Commits; len(commits) != nodes {
		t.Fatalf("commits = %d, want all %d nodes the response carried", len(commits), nodes)
	}
	for i, c := range got[ref].Commits {
		if want := fmt.Sprintf("%040d", i); c.OID != want {
			t.Fatalf("commit %d = %s, want %s: the response order is gh's order", i, c.OID, want)
		}
	}
}

func TestCommitsChunksAtFive(t *testing.T) {
	p, fake := newProvider(t, emptyCommitsResponse)
	var refs []forge.ChangeRef
	for n := 1; n <= 6; n++ {
		refs = append(refs, forge.ChangeRef{Repo: alpha, Number: n})
	}

	got, err := p.Commits(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}

	posts := fake.posts()
	if len(posts) != 2 {
		t.Fatalf("POSTs = %d, want 2", len(posts))
	}
	selections := 0
	for _, post := range posts {
		n := len(prAlias.FindAllString(post.Query, -1))
		if n > commitsChunk {
			t.Errorf("chunk has %d selections, want <= %d", n, commitsChunk)
		}
		selections += n
	}
	if selections != 6 {
		t.Errorf("selections = %d, want 6", selections)
	}
	for _, ref := range refs {
		if res, ok := got[ref]; !ok || res.Err != nil {
			t.Errorf("%v: got %+v ok=%v", ref, res, ok)
		}
	}
}

func TestCommitsPerRefOutcomes(t *testing.T) {
	resp := fmt.Sprintf(`{
		"data": {"r0": {"pr9": null, "pr5": %s}},
		"errors": [{"type": "NOT_FOUND", "path": ["r0", "pr9"], "message": "Could not resolve to a PullRequest with the number of 9."}]
	}`, emptyCommits)
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
	missing, ok := forge.ChangeRef{Repo: alpha, Number: 9}, forge.ChangeRef{Repo: alpha, Number: 5}

	got, err := p.Commits(context.Background(), []forge.ChangeRef{missing, ok})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got[missing].Err, forge.ErrNotFound) {
		t.Errorf("alpha#9 err = %v, want ErrNotFound", got[missing].Err)
	}
	if got[ok].Err != nil {
		t.Errorf("alpha#5 err = %v, want nil", got[ok].Err)
	}
}

func TestCommitsPartialErrorFailsOnlyThatRef(t *testing.T) {
	resp := fmt.Sprintf(`{
		"data": {"r0": {"pr5": {"commits": null}, "pr6": %s}},
		"errors": [{"type": "INTERNAL", "path": ["r0", "pr5", "commits"], "message": "commit list timed out"}]
	}`, emptyCommits)
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
	bad, good := forge.ChangeRef{Repo: alpha, Number: 5}, forge.ChangeRef{Repo: alpha, Number: 6}

	got, err := p.Commits(context.Background(), []forge.ChangeRef{bad, good})
	if err != nil {
		t.Fatal(err)
	}
	if res := got[bad]; res.Err == nil || errors.Is(res.Err, forge.ErrNotFound) || !strings.Contains(res.Err.Error(), "commit list timed out") {
		t.Errorf("alpha#5 err = %v, want the nested error", res.Err)
	}
	if got[good].Err != nil {
		t.Errorf("alpha#6 err = %v, want nil", got[good].Err)
	}
}

func TestCommitsHTTPFailureFailsChunkRefs(t *testing.T) {
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) {
		http.Error(w, "boom", http.StatusBadGateway)
	})
	refs := []forge.ChangeRef{{Repo: alpha, Number: 5}, {Repo: beta, Number: 1}}

	got, err := p.Commits(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range refs {
		if got[ref].Err == nil {
			t.Errorf("%v: err = nil, want the HTTP failure", ref)
		}
	}
}

func TestCommitsSkipsInvalidNumbers(t *testing.T) {
	p, fake := newProvider(t, emptyCommitsResponse)
	refs := []forge.ChangeRef{{Repo: alpha, Number: 5}, {Repo: alpha, Number: 0}, {Repo: alpha, Number: -1}, {Repo: alpha, Number: 1 << 40}}

	got, err := p.Commits(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	posts := fake.posts()
	if len(posts) != 1 || !strings.Contains(posts[0].Query, "pr5:") {
		t.Fatalf("posts = %+v, want one request containing only pr5", posts)
	}
	for _, q := range posts {
		for _, bad := range []string{"pr0", "pr-1", "1099511627776"} {
			if strings.Contains(q.Query, bad) {
				t.Errorf("query contains %q:\n%s", bad, q.Query)
			}
		}
	}
	if got[refs[0]].Err != nil {
		t.Errorf("alpha#5 err = %v, want nil", got[refs[0]].Err)
	}
	for _, r := range refs[1:] {
		if !errors.Is(got[r].Err, forge.ErrNotFound) {
			t.Errorf("%v err = %v, want ErrNotFound", r, got[r].Err)
		}
	}
}

// TestCommitsInvalidRefsAloneMakeNoRequest pins that an all-invalid batch never
// reaches the network: the caller's budget is untouched.
func TestCommitsInvalidRefsAloneMakeNoRequest(t *testing.T) {
	p, fake := newProvider(t, emptyCommitsResponse)

	got, err := p.Commits(context.Background(), []forge.ChangeRef{{Repo: alpha, Number: 0}, {Repo: beta, Number: -7}})
	if err != nil {
		t.Fatal(err)
	}
	if posts := fake.posts(); len(posts) != 0 {
		t.Errorf("posts = %d, want 0", len(posts))
	}
	for _, ref := range []forge.ChangeRef{{Repo: alpha, Number: 0}, {Repo: beta, Number: -7}} {
		if !errors.Is(got[ref].Err, forge.ErrNotFound) {
			t.Errorf("%v err = %v, want ErrNotFound", ref, got[ref].Err)
		}
	}
}
