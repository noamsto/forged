package cache

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/forgetest"
)

var commitsT0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func commitRef(n int) forge.ChangeRef { return forge.ChangeRef{Repo: repoA, Number: n} }

func commitChange(n int, sha string, updated time.Time) forge.Change {
	c := openChange(repoA, n)
	c.Head.SHA = sha
	c.UpdatedAt = updated
	return c
}

func commitScript(n int, oid string) []forge.Commit {
	return []forge.Commit{
		{OID: oid, MessageHeadline: "first", CommittedDate: commitsT0,
			Authors: []forge.CommitAuthor{{ID: "U1", Login: "octocat", Name: "Octo Cat", Email: "o@e.com"}}},
		{OID: oid + "2", MessageHeadline: "second", CommittedDate: commitsT0.Add(time.Minute)},
	}
}

func scriptCommits(f *forgetest.Fake, n int, oid string) []forge.Commit {
	cs := commitScript(n, oid)
	f.SetCommits(commitRef(n), cs)
	return cs
}

func mustReadCommits(t *testing.T, c *Cache, o ReadOpts, refs ...forge.ChangeRef) []forge.Change {
	t.Helper()
	got, err := c.ReadCommits(context.Background(), refs, o)
	if err != nil {
		t.Fatalf("ReadCommits: %v", err)
	}
	return got
}

func wantCommits(t *testing.T, got, want []forge.Commit) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("commits = %+v, want %+v", got, want)
	}
}

func TestReadCommitsServesFreshWithoutProviderCalls(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
	want := scriptCommits(fake, 1, "oid")

	got := mustReadCommits(t, c, maxAge(time.Minute), commitRef(1))
	if len(got) != 1 {
		t.Fatalf("got %d changes, want change 1 with the scripted commits", len(got))
	}
	wantCommits(t, got[0].Commits, want)

	again := mustReadCommits(t, c, maxAge(time.Minute), commitRef(1))
	wantCommits(t, again[0].Commits, want)
	wantCalls(t, fake, "Commits", 1)
	wantCalls(t, fake, "GetMany", 1)

	if cached := mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{}); cached.Changes[0].Commits != nil {
		t.Fatal("cached change value holds commits")
	}
}

func TestReadCommitsRefetchesWhenHeadMoves(t *testing.T) {
	tests := []struct {
		name  string
		moved forge.Change
	}{
		{"new head", commitChange(1, "b", commitsT0)},
		// A newer updatedAt alone is a moved change too: GitHub pushes a
		// rebase's new head with it, and a comment does not bump it.
		{"updatedAt bump", commitChange(1, "a", commitsT0.Add(time.Minute))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _, fake := newTestCache(t)
			fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
			scriptCommits(fake, 1, "old")
			mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))

			fake.SetChanges(repoA, []forge.Change{tt.moved})
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
			want := scriptCommits(fake, 1, "new")

			got := mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
			wantCalls(t, fake, "Commits", 2)
			wantCommits(t, got[0].Commits, want)
		})
	}
}

func TestReadCommitsRefetchesAfterInvalidate(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
	mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))

	mustInvalidate(t, c, forge.ChangeKey(repoA, 1))
	mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
	wantCalls(t, fake, "Commits", 2)
}

func TestReadCommitsBatchesUniqueSortedRefs(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{
		commitChange(1, "a", commitsT0), commitChange(2, "a", commitsT0), commitChange(3, "a", commitsT0),
	})
	for _, n := range []int{1, 2, 3} {
		scriptCommits(fake, n, "oid")
	}
	refs := []forge.ChangeRef{commitRef(3), commitRef(1), commitRef(2), commitRef(1)}

	got := mustReadCommits(t, c, maxAge(time.Hour), refs...)
	wantCalls(t, fake, "Commits", 1)
	want := [][]forge.ChangeRef{{commitRef(1), commitRef(2), commitRef(3)}}
	if gotRefs := fake.CommitsRefs(); !slices.EqualFunc(gotRefs, want, slices.Equal) {
		t.Fatalf("Commits refs = %v, want %v", gotRefs, want)
	}
	if len(got) != 4 || got[0].Number != 3 || got[1].Number != 1 || got[2].Number != 2 || got[3].Number != 1 {
		t.Fatalf("result order = %v, want 3,1,2,1", []int{got[0].Number, got[1].Number, got[2].Number, got[3].Number})
	}
	for i, wantN := range []int{3, 1, 2, 1} {
		if got[i].Commits == nil {
			t.Fatalf("change %d has no commits", wantN)
		}
	}

	mustReadCommits(t, c, maxAge(time.Hour), refs...)
	wantCalls(t, fake, "Commits", 1)
}

func TestReadCommitsUnsupportedProvider(t *testing.T) {
	c, fake := newPlainCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})

	_, err := c.ReadCommits(context.Background(), []forge.ChangeRef{commitRef(1)}, ReadOpts{})
	if !errors.Is(err, forge.ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	wantCalls(t, fake, "GetMany", 0)
}

func TestReadCommitsRefetchesWhenOlderThanMaxAge(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
	scriptCommits(fake, 1, "oid")

	mustReadCommits(t, c, maxAge(time.Minute), commitRef(1))
	clk.Advance(30 * time.Second)
	mustReadCommits(t, c, maxAge(time.Minute), commitRef(1))
	wantCalls(t, fake, "Commits", 1)

	clk.Advance(31 * time.Second)
	mustReadCommits(t, c, maxAge(time.Minute), commitRef(1))
	wantCalls(t, fake, "Commits", 2)

	mustReadCommits(t, c, maxAge(0), commitRef(1))
	wantCalls(t, fake, "Commits", 3)
}

// gatedCommits blocks Commits until release is closed.
type gatedCommits struct {
	*forgetest.Fake
	entered chan struct{}
	release chan struct{}
}

func (g *gatedCommits) Commits(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.CommitsResult, error) {
	g.entered <- struct{}{}
	<-g.release
	return g.Fake.Commits(ctx, refs)
}

func TestReadCommitsFetchStartedBeforeChangeMovedIsNotFresh(t *testing.T) {
	tests := []struct {
		name   string
		moved  forge.Change
		moveTo func(*testing.T, *Cache)
	}{
		{"new head", commitChange(1, "b", commitsT0), func(t *testing.T, c *Cache) {
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
		}},
		{"updatedAt bump", commitChange(1, "a", commitsT0.Add(time.Minute)), func(t *testing.T, c *Cache) {
			mustRead(t, c, forge.ChangeKey(repoA, 1), maxAge(0))
		}},
		{"invalidate", commitChange(1, "a", commitsT0), func(t *testing.T, c *Cache) {
			mustInvalidate(t, c, forge.ChangeKey(repoA, 1))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, clk, fake := newTestCache(t)
			g := &gatedCommits{Fake: fake, entered: make(chan struct{}, 8), release: make(chan struct{})}
			c := New(map[string]forge.Provider{provKey: g}, func() Options {
				o := DefaultOptions()
				o.Clock, o.BatchWindow = clk, 0
				return o
			}())
			fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
			scriptCommits(fake, 1, "oid")

			done := make(chan error, 1)
			go func() {
				_, err := c.ReadCommits(context.Background(), []forge.ChangeRef{commitRef(1)}, maxAge(time.Hour))
				done <- err
			}()
			<-g.entered
			fake.SetChanges(repoA, []forge.Change{tt.moved})
			tt.moveTo(t, c)
			close(g.release)
			if err := <-done; err != nil {
				t.Fatalf("ReadCommits: %v", err)
			}

			mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
			wantCalls(t, fake, "Commits", 2)
			mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
			wantCalls(t, fake, "Commits", 2)
		})
	}
}

func TestReadCommitsFailureIsNotCachedAndReturned(t *testing.T) {
	c, _, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
	scriptCommits(fake, 1, "old")
	mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
	mustInvalidate(t, c, forge.ChangeKey(repoA, 1))

	boom := errors.New("boom")
	fake.SetError("Commits", boom)
	if _, err := c.ReadCommits(context.Background(), []forge.ChangeRef{commitRef(1)}, maxAge(time.Hour)); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want boom", err)
	}

	fake.SetError("Commits", nil)
	want := scriptCommits(fake, 1, "new")
	got := mustReadCommits(t, c, maxAge(time.Hour), commitRef(1))
	wantCalls(t, fake, "Commits", 3)
	wantCommits(t, got[0].Commits, want)
}

func TestReadCommitsRateLimitPausesProvider(t *testing.T) {
	c, clk, fake := newTestCache(t)
	fake.SetChanges(repoA, []forge.Change{commitChange(1, "a", commitsT0)})
	mustRead(t, c, forge.ChangeKey(repoA, 1), ReadOpts{})
	fake.SetError("Commits", &forge.RateLimitError{RetryAfter: clk.Now().Add(time.Minute)})

	for range 2 {
		_, err := c.ReadCommits(context.Background(), []forge.ChangeRef{commitRef(1)}, maxAge(time.Hour))
		var rl *forge.RateLimitError
		if !errors.As(err, &rl) {
			t.Fatalf("err = %v, want RateLimitError", err)
		}
	}
	wantCalls(t, fake, "Commits", 1)
}
