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

const emptyConversation = `{"reviewThreads":{"pageInfo":{"hasNextPage":false},"nodes":[]},` +
	`"comments":{"pageInfo":{"hasNextPage":false},"nodes":[]},` +
	`"reviews":{"pageInfo":{"hasNextPage":false},"nodes":[]}}`

// emptyConversationResponse answers a single-repo batch with an empty
// conversation for every pr<N> alias.
func emptyConversationResponse(w http.ResponseWriter, req gqlRequest, _ int) {
	var prs []string
	for _, m := range prAlias.FindAllStringSubmatch(req.Query, -1) {
		prs = append(prs, fmt.Sprintf(`"pr%s":%s`, m[1], emptyConversation))
	}
	_, _ = fmt.Fprintf(w, `{"data":{"r0":{%s}}}`, strings.Join(prs, ","))
}

func TestConversationsMapsFixtureInOnePost(t *testing.T) {
	p, fake := newProvider(t, serveFixture("conversation_two_prs.json", t))
	r5, r6 := forge.ChangeRef{Repo: alpha, Number: 5}, forge.ChangeRef{Repo: alpha, Number: 6}

	got, err := p.Conversations(context.Background(), []forge.ChangeRef{r5, r6})
	if err != nil {
		t.Fatal(err)
	}

	posts := fake.posts()
	if len(posts) != 1 {
		t.Fatalf("POSTs = %d, want 1", len(posts))
	}
	for _, want := range []string{
		"pr5:pullRequest(number:5)", "pr6:pullRequest(number:6)",
		"reviewThreads(first:100){pageInfo{hasNextPage}", "isResolved isOutdated path line startLine resolvedBy{login}",
		"comments(first:50){pageInfo{hasNextPage}", "comments(first:100){pageInfo{hasNextPage}",
		"reviews(first:100){pageInfo{hasNextPage}", "commit{oid}", "authorAssociation",
	} {
		if !strings.Contains(posts[0].Query, want) {
			t.Errorf("query missing %q:\n%s", want, posts[0].Query)
		}
	}

	if got[r5].Err != nil || got[r6].Err != nil {
		t.Fatalf("errors: %v, %v", got[r5].Err, got[r6].Err)
	}
	c := got[r5].Conversation
	if c.ThreadsTruncated || c.CommentsTruncated || c.ReviewsTruncated {
		t.Errorf("top-level truncation flags set: %+v", c)
	}

	if len(c.ReviewThreads) != 2 {
		t.Fatalf("threads = %d, want 2", len(c.ReviewThreads))
	}
	resolved := c.ReviewThreads[0]
	if resolved.ID != "PRRT_kwDOAAAB5a" || !resolved.Resolved || resolved.Outdated ||
		resolved.Path != "internal/upload/retry.go" || resolved.Line != 42 || resolved.StartLine != 40 ||
		resolved.ResolvedBy == nil || resolved.ResolvedBy.Login != "grace" || resolved.CommentsTruncated {
		t.Errorf("resolved thread = %+v", resolved)
	}
	if len(resolved.Comments) != 2 {
		t.Fatalf("resolved thread comments = %d, want 2", len(resolved.Comments))
	}
	wantComment := forge.Comment{
		ID:                "PRRC_kwDOAAAB5a2",
		Author:            forge.Actor{Login: "ada", Name: "Ada Lovelace", ID: "MDQ6VXNlcjE="},
		Body:              "Yes, fixed.",
		URL:               "https://github.com/acme/alpha/pull/5#discussion_r1002",
		CreatedAt:         time.Date(2024, 5, 1, 10, 30, 0, 0, time.UTC),
		UpdatedAt:         time.Date(2024, 5, 1, 10, 31, 0, 0, time.UTC),
		AuthorAssociation: "OWNER",
	}
	if resolved.Comments[1] != wantComment {
		t.Errorf("comment = %+v, want %+v", resolved.Comments[1], wantComment)
	}

	outdated := c.ReviewThreads[1]
	if outdated.Resolved || !outdated.Outdated || outdated.Line != 0 || outdated.StartLine != 0 ||
		outdated.ResolvedBy != nil || !outdated.CommentsTruncated {
		t.Errorf("outdated thread = %+v", outdated)
	}
	if len(outdated.Comments) != 1 || outdated.Comments[0].Author != (forge.Actor{}) {
		t.Errorf("ghost comment = %+v, want an empty Actor", outdated.Comments)
	}

	if len(c.Comments) != 1 || c.Comments[0].Author != (forge.Actor{Login: "copilot", IsBot: true}) {
		t.Errorf("issue comments = %+v", c.Comments)
	}
	if len(c.Reviews) != 2 {
		t.Fatalf("reviews = %d, want 2", len(c.Reviews))
	}
	wantReview := forge.Review{
		ID:                "PRR_kwDOAAAB5a",
		Author:            forge.Actor{Login: "grace", Name: "Grace Hopper", ID: "MDQ6VXNlcjI="},
		State:             "changes_requested",
		Body:              "See inline.",
		SubmittedAt:       time.Date(2024, 5, 1, 10, 22, 0, 0, time.UTC),
		AuthorAssociation: "MEMBER",
		CommitOID:         "1111111111111111111111111111111111111111",
	}
	if c.Reviews[0] != wantReview {
		t.Errorf("review = %+v, want %+v", c.Reviews[0], wantReview)
	}
	if c.Reviews[1].State != "approved" {
		t.Errorf("second review state = %q, want approved", c.Reviews[1].State)
	}

	empty := got[r6].Conversation
	if len(empty.ReviewThreads) != 0 || len(empty.Comments) != 0 || len(empty.Reviews) != 0 {
		t.Errorf("empty conversation = %+v", empty)
	}
}

func TestConversationsChunksAtFive(t *testing.T) {
	p, fake := newProvider(t, emptyConversationResponse)
	var refs []forge.ChangeRef
	for n := 1; n <= 6; n++ {
		refs = append(refs, forge.ChangeRef{Repo: alpha, Number: n})
	}

	got, err := p.Conversations(context.Background(), refs)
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
		if n > conversationChunk {
			t.Errorf("chunk has %d selections, want <= %d", n, conversationChunk)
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

func TestConversationsManyChunksAllMerged(t *testing.T) {
	p, fake := newProvider(t, emptyConversationResponse)
	var refs []forge.ChangeRef
	for n := 1; n <= 45; n++ {
		refs = append(refs, forge.ChangeRef{Repo: alpha, Number: n})
	}

	got, err := p.Conversations(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if posts := len(fake.posts()); posts != 9 {
		t.Errorf("POSTs = %d, want 9", posts)
	}
	if len(got) != len(refs) {
		t.Fatalf("results = %d, want %d", len(got), len(refs))
	}
	for _, ref := range refs {
		if got[ref].Err != nil {
			t.Errorf("%v: %v", ref, got[ref].Err)
		}
	}
}

func TestConversationsTruncationFlagsPerConnection(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		threads, comments, rvs bool
		wantT, wantC, wantR    bool
	}{
		{name: "threads", threads: true, wantT: true},
		{name: "comments", comments: true, wantC: true},
		{name: "reviews", rvs: true, wantR: true},
		{name: "all", threads: true, comments: true, rvs: true, wantT: true, wantC: true, wantR: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := fmt.Sprintf(`{"data":{"r0":{"pr5":{`+
				`"reviewThreads":{"pageInfo":{"hasNextPage":%t},"nodes":[]},`+
				`"comments":{"pageInfo":{"hasNextPage":%t},"nodes":[]},`+
				`"reviews":{"pageInfo":{"hasNextPage":%t},"nodes":[]}}}}}`, tc.threads, tc.comments, tc.rvs)
			p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
			ref := forge.ChangeRef{Repo: alpha, Number: 5}

			got, err := p.Conversations(context.Background(), []forge.ChangeRef{ref})
			if err != nil || got[ref].Err != nil {
				t.Fatalf("err = %v, ref err = %v", err, got[ref].Err)
			}
			c := got[ref].Conversation
			if c.ThreadsTruncated != tc.wantT || c.CommentsTruncated != tc.wantC || c.ReviewsTruncated != tc.wantR {
				t.Errorf("flags = threads %t comments %t reviews %t, want %t %t %t",
					c.ThreadsTruncated, c.CommentsTruncated, c.ReviewsTruncated, tc.wantT, tc.wantC, tc.wantR)
			}
		})
	}
}

func TestConversationsPerRefOutcomes(t *testing.T) {
	resp := fmt.Sprintf(`{
		"data": {"r0": {"pr9": null, "pr5": %s}},
		"errors": [{"type": "NOT_FOUND", "path": ["r0", "pr9"], "message": "Could not resolve to a PullRequest with the number of 9."}]
	}`, emptyConversation)
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
	missing, ok := forge.ChangeRef{Repo: alpha, Number: 9}, forge.ChangeRef{Repo: alpha, Number: 5}

	got, err := p.Conversations(context.Background(), []forge.ChangeRef{missing, ok})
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

func TestConversationsPartialErrorFailsOnlyThatRef(t *testing.T) {
	resp := fmt.Sprintf(`{
		"data": {"r0": {"pr5": {"reviewThreads": null, "comments": {"pageInfo":{"hasNextPage":false},"nodes":[]}, "reviews": null}, "pr6": %s}},
		"errors": [{"type": "INTERNAL", "path": ["r0", "pr5", "reviewThreads"], "message": "threads timed out"}]
	}`, emptyConversation)
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(resp)) })
	bad, good := forge.ChangeRef{Repo: alpha, Number: 5}, forge.ChangeRef{Repo: alpha, Number: 6}

	got, err := p.Conversations(context.Background(), []forge.ChangeRef{bad, good})
	if err != nil {
		t.Fatal(err)
	}
	if res := got[bad]; res.Err == nil || errors.Is(res.Err, forge.ErrNotFound) || !strings.Contains(res.Err.Error(), "threads timed out") {
		t.Errorf("alpha#5 err = %v, want the nested error", res.Err)
	}
	if got[good].Err != nil {
		t.Errorf("alpha#6 err = %v, want nil", got[good].Err)
	}
}

func TestConversationsHTTPFailureFailsChunkRefs(t *testing.T) {
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) {
		http.Error(w, "boom", http.StatusBadGateway)
	})
	refs := []forge.ChangeRef{{Repo: alpha, Number: 5}, {Repo: beta, Number: 1}}

	got, err := p.Conversations(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range refs {
		if got[ref].Err == nil {
			t.Errorf("%v: err = nil, want the HTTP failure", ref)
		}
	}
}

func TestConversationsSkipsInvalidNumbers(t *testing.T) {
	p, fake := newProvider(t, emptyConversationResponse)
	refs := []forge.ChangeRef{{Repo: alpha, Number: 5}, {Repo: alpha, Number: -1}, {Repo: alpha, Number: 1 << 40}}

	got, err := p.Conversations(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	posts := fake.posts()
	if len(posts) != 1 || !strings.Contains(posts[0].Query, "pr5:") || strings.Contains(posts[0].Query, "pr-1") || strings.Contains(posts[0].Query, "1099511627776") {
		t.Fatalf("posts = %+v, want one request containing only pr5", posts)
	}
	if got[refs[0]].Err != nil {
		t.Errorf("alpha#5 err = %v", got[refs[0]].Err)
	}
	for _, r := range refs[1:] {
		if !errors.Is(got[r].Err, forge.ErrNotFound) {
			t.Errorf("%v err = %v, want ErrNotFound", r, got[r].Err)
		}
	}
}

func TestViewer(t *testing.T) {
	p, fake := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) {
		_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"ada"}}}`))
	})

	login, err := p.Viewer(context.Background())
	if err != nil || login != "ada" {
		t.Fatalf("Viewer = %q, %v; want ada", login, err)
	}
	if posts := fake.posts(); len(posts) != 1 || !strings.Contains(posts[0].Query, "viewer{login}") {
		t.Errorf("posts = %+v", posts)
	}
}

func TestViewerEmptyLoginFails(t *testing.T) {
	for name, body := range map[string]string{
		"empty login": `{"data":{"viewer":{"login":""}}}`,
		"null viewer": `{"data":{"viewer":null}}`,
		"no data":     `{"data":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) { _, _ = w.Write([]byte(body)) })
			if login, err := p.Viewer(context.Background()); err == nil {
				t.Fatalf("Viewer = %q, nil; want an error", login)
			}
		})
	}
}

func TestViewerSurfacesGraphQLError(t *testing.T) {
	p, _ := newProvider(t, func(w http.ResponseWriter, _ gqlRequest, _ int) {
		_, _ = w.Write([]byte(`{"data":null,"errors":[{"type":"FORBIDDEN","message":"Resource not accessible"}]}`))
	})
	if _, err := p.Viewer(context.Background()); err == nil || !strings.Contains(err.Error(), "Resource not accessible") {
		t.Fatalf("Viewer err = %v, want the GraphQL error", err)
	}
}
