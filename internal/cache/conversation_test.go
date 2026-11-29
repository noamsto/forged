package cache

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/forgetest"
)

var convT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func convRef(n int) forge.ChangeRef { return forge.ChangeRef{Repo: repoA, Number: n} }

func convChange(n int, sha string, updated time.Time) forge.Change {
	c := openChange(repoA, n)
	c.Head.SHA = sha
	c.UpdatedAt = updated
	return c
}

func scriptConversation(f *forgetest.Fake, n int, body string) forge.Conversation {
	conv := forge.Conversation{Comments: []forge.Comment{{ID: "c", Body: body}}}
	f.SetConversation(convRef(n), conv)
	return conv
}

func mustReadConversations(t *testing.T, c *Cache, o ReadOpts, refs ...forge.ChangeRef) []forge.Change {
	t.Helper()
	got, err := c.ReadConversations(context.Background(), refs, o)
	if err != nil {
		t.Fatalf("ReadConversations: %v", err)
	}
	return got
}

func TestReadConversationsServesFreshWithoutProviderCalls(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})
	want := scriptConversation(fake, 1, "first")

	got := mustReadConversations(t, c, maxAge(time.Minute), convRef(1))
	if len(got) != 1 || got[0].Conversation == nil || got[0].Conversation.Comments[0].Body != want.Comments[0].Body {
		t.Fatalf("got %+v, want change 1 with the scripted conversation", got)
	}
	again := mustReadConversations(t, c, maxAge(time.Minute), convRef(1))
	if again[0].Conversation == nil || again[0].Conversation.Comments[0].Body != "first" {
		t.Fatalf("second read lost the conversation: %+v", again[0].Conversation)
	}
	wantCalls(t, fake, "Conversations", 1)
	wantCalls(t, fake, "GetMany", 1)

	if cached := mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{}); cached.Changes[0].Conversation != nil {
		t.Fatal("cached change value holds a conversation")
	}
}

func TestReadConversationsRefetchesWhenOlderThanMaxAge(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})

	mustReadConversations(t, c, maxAge(time.Minute), convRef(1))
	clk.Advance(30 * time.Second)
	mustReadConversations(t, c, maxAge(time.Minute), convRef(1))
	wantCalls(t, fake, "Conversations", 1)

	clk.Advance(31 * time.Second)
	mustReadConversations(t, c, maxAge(time.Minute), convRef(1))
	wantCalls(t, fake, "Conversations", 2)

	mustReadConversations(t, c, maxAge(0), convRef(1))
	wantCalls(t, fake, "Conversations", 3)
}

func TestReadConversationsUsesDefaultMaxAge(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})

	mustReadConversations(t, c, ReadOpts{}, convRef(1))
	clk.Advance(DefaultOptions().DefaultMaxAge - time.Second)
	mustReadConversations(t, c, ReadOpts{}, convRef(1))
	wantCalls(t, fake, "Conversations", 1)

	clk.Advance(2 * time.Second)
	mustReadConversations(t, c, ReadOpts{}, convRef(1))
	wantCalls(t, fake, "Conversations", 2)
}

func TestReadConversationsRefetchesWhenChangeMoved(t *testing.T) {
	tests := []struct {
		name  string
		moved forge.Change
		calls int
	}{
		{"updatedAt bump", convChange(1, "a", convT0.Add(time.Minute)), 2},
		{"new head", convChange(1, "b", convT0), 2},
		{"unchanged refetch", convChange(1, "a", convT0), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, fake := newTestCache(t)
			fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})
			mustReadConversations(t, c, maxAge(time.Hour), convRef(1))

			fake.SetChanges(repoA, []forge.Change{tt.moved})
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
			mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
			wantCalls(t, fake, "Conversations", tt.calls)
		})
	}
}

func TestReadConversationsRefetchesAfterInvalidate(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))

	mustInvalidate(t, c, forge.ChangeKey(repoA, 1))
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	wantCalls(t, fake, "Conversations", 2)
}

func TestReadConversationsRefetchesAfterRepoOpenInvalidate(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0), convChange(2, "a", convT0)})
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1), convRef(2))

	mustInvalidate(t, c, forge.RepoOpen(repoA))
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1), convRef(2))
	wantCalls(t, fake, "Conversations", 2)
}

func TestReadConversationsRefetchesAfterByBranchInvalidate(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{withBranch(convChange(1, "a", convT0), "feature")})
	k := forge.ByBranch(repoA, "feature")
	mustRead(t, c, k, ReadOpts{})
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))

	mustInvalidate(t, c, k)
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	wantCalls(t, fake, "Conversations", 2)
}

func TestReadConversationsBatchesOnlyStaleRefs(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0), convChange(2, "a", convT0), convChange(3, "a", convT0)})
	refs := []forge.ChangeRef{convRef(3), convRef(1), convRef(2)}

	got := mustReadConversations(t, c, maxAge(time.Hour), refs...)
	wantCalls(t, fake, "Conversations", 1)
	if len(got) != 3 || got[0].Number != 3 || got[1].Number != 1 || got[2].Number != 2 {
		t.Fatalf("result order = %v, want 3,1,2", []int{got[0].Number, got[1].Number, got[2].Number})
	}

	mustInvalidate(t, c, forge.ChangeKey(repoA, 2))
	getMany := fake.Calls("GetMany")
	mustReadConversations(t, c, maxAge(time.Hour), refs...)

	want := [][]forge.ChangeRef{{convRef(1), convRef(2), convRef(3)}, {convRef(2)}}
	if gotRefs := fake.ConversationRefs(); !slices.EqualFunc(gotRefs, want, slices.Equal) {
		t.Fatalf("Conversations refs = %v, want %v", gotRefs, want)
	}
	wantCalls(t, fake, "GetMany", getMany)
}

// gatedConversations blocks Conversations until release is closed.
type gatedConversations struct {
	*forgetest.Fake
	entered chan struct{}
	release chan struct{}
}

func (g *gatedConversations) Conversations(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.ConversationResult, error) {
	g.entered <- struct{}{}
	<-g.release
	return g.Fake.Conversations(ctx, refs)
}

func TestReadConversationsFetchStartedBeforeChangeMovedIsNotFresh(t *testing.T) {
	tests := []struct {
		name   string
		moved  forge.Change
		moveTo func(*testing.T, *Cache)
	}{
		{"new head", convChange(1, "b", convT0), func(t *testing.T, c *Cache) {
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
		}},
		{"updatedAt bump", convChange(1, "a", convT0.Add(time.Minute)), func(t *testing.T, c *Cache) {
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
		}},
		{"invalidate", convChange(1, "a", convT0), func(t *testing.T, c *Cache) {
			mustInvalidate(t, c, forge.ChangeKey(repoA, 1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, clk, fake := newTestCache(t)
			g := &gatedConversations{Fake: fake, entered: make(chan struct{}, 8), release: make(chan struct{})}
			c := New(map[string]forge.Provider{provKey: g}, func() Options {
				o := DefaultOptions()
				o.Clock, o.BatchWindow = clk, 0
				return o
			}())
			fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})

			done := make(chan error, 1)
			go func() {
				_, err := c.ReadConversations(context.Background(), []forge.ChangeRef{convRef(1)}, maxAge(time.Hour))
				done <- err
			}()
			<-g.entered
			fake.SetChanges(repoA, []forge.Change{tt.moved})
			tt.moveTo(t, c)
			close(g.release)
			if err := <-done; err != nil {
				t.Fatalf("ReadConversations: %v", err)
			}

			mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
			wantCalls(t, fake, "Conversations", 2)
			mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
			wantCalls(t, fake, "Conversations", 2)
		})
	}
}

func TestReadConversationsFailureIsNotCachedAndReturned(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})
	scriptConversation(fake, 1, "old")
	mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	mustInvalidate(t, c, forge.ChangeKey(repoA, 1))

	boom := errors.New("boom")
	fake.SetError("Conversations", boom)
	if _, err := c.ReadConversations(context.Background(), []forge.ChangeRef{convRef(1)}, maxAge(time.Hour)); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}

	fake.SetError("Conversations", nil)
	scriptConversation(fake, 1, "new")
	got := mustReadConversations(t, c, maxAge(time.Hour), convRef(1))
	wantCalls(t, fake, "Conversations", 3)
	if got[0].Conversation == nil || got[0].Conversation.Comments[0].Body != "new" {
		t.Fatalf("conversation = %+v, want the refetched one", got[0].Conversation)
	}
}

func TestReadConversationsRateLimitPausesProvider(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	fake.SetError("Conversations", &forge.RateLimitError{RetryAfter: clk.Now().Add(time.Minute)})

	for range 2 {
		_, err := c.ReadConversations(context.Background(), []forge.ChangeRef{convRef(1)}, maxAge(time.Hour))
		var rl *forge.RateLimitError
		if !errors.As(err, &rl) {
			t.Fatalf("err = %v, want RateLimitError", err)
		}
	}
	wantCalls(t, fake, "Conversations", 1)
}

func TestReadConversationsAbsentChangeIsNotFound(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})

	_, err := c.ReadConversations(context.Background(), []forge.ChangeRef{convRef(1), convRef(9)}, maxAge(time.Hour))
	if !errors.Is(err, forge.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// plainProvider hides the optional interfaces of the fake behind forge.Provider.
type plainProvider struct{ forge.Provider }

func newPlainCache(t *testing.T) (*Cache, *forgetest.Fake) {
	t.Helper()
	fake := forgetest.New()
	o := DefaultOptions()
	o.BatchWindow = 0
	return New(map[string]forge.Provider{provKey: plainProvider{fake}}, o), fake
}

func TestReadConversationsUnsupportedProvider(t *testing.T) {
	c, fake := newPlainCache(t)
	fake.SetChanges(repoA, []forge.Change{convChange(1, "a", convT0)})

	_, err := c.ReadConversations(context.Background(), []forge.ChangeRef{convRef(1)}, ReadOpts{})
	if !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	wantCalls(t, fake, "GetMany", 0)
}

func TestViewerIsFetchedOncePerProvider(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetViewer("octocat")

	for range 3 {
		got, err := c.Viewer(context.Background(), repoA)
		if err != nil || got != "octocat" {
			t.Fatalf("Viewer = %q, %v", got, err)
		}
	}
	if got, err := c.Viewer(context.Background(), repoB); err != nil || got != "octocat" {
		t.Fatalf("Viewer(repoB) = %q, %v", got, err)
	}
	wantCalls(t, fake, "Viewer", 1)
}

func TestViewerCoalescesConcurrentCalls(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetViewer("octocat")
	fake.Gate()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if got, err := c.Viewer(context.Background(), repoA); err != nil || got != "octocat" {
				t.Errorf("Viewer = %q, %v", got, err)
			}
		})
	}
	waitEntered(t, fake, "Viewer")
	fake.Release()
	wg.Wait()
	wantCalls(t, fake, "Viewer", 1)
}

func TestViewerErrorIsNotCached(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetViewer("octocat")
	boom := errors.New("boom")
	fake.SetError("Viewer", boom)

	if _, err := c.Viewer(context.Background(), repoA); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}
	fake.SetError("Viewer", nil)
	if got, err := c.Viewer(context.Background(), repoA); err != nil || got != "octocat" {
		t.Fatalf("Viewer = %q, %v", got, err)
	}
	wantCalls(t, fake, "Viewer", 2)
}

func TestViewerUnsupportedProvider(t *testing.T) {
	c, _ := newPlainCache(t)

	if _, err := c.Viewer(context.Background(), repoA); !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}

func TestViewerUnknownProvider(t *testing.T) {
	c, _, _ := newTestCache(t)

	other := forge.RepoRef{Forge: "gitlab", Host: "gitlab.com", Owner: "o", Name: "a"}
	if _, err := c.Viewer(context.Background(), other); !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
}
