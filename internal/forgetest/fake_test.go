package forgetest_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/forgetest"
)

func change(r forge.RepoRef, n int, s forge.State, branch string) forge.Change {
	c := forge.Change{Repo: r, Number: n, State: s}
	c.Head.Ref = branch
	return c
}

func TestFake(t *testing.T) {
	ctx := context.Background()
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	bad := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "bad"}
	f := forgetest.New()
	f.SetChanges(r, []forge.Change{
		change(r, 1, forge.StateOpen, "a"),
		change(r, 3, forge.StateOpen, "b"),
		change(r, 2, forge.StateMerged, "a"),
	})
	f.SetChanges(bad, []forge.Change{change(bad, 1, forge.StateOpen, "a")})

	open, err := f.ListOpen(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || open[0].Number != 3 || open[1].Number != 1 {
		t.Fatalf("ListOpen = %+v, want numbers [3 1]", open)
	}

	f.FailRepo(bad, errors.New("boom"))
	refs := []forge.ChangeRef{{Repo: r, Number: 9}, {Repo: r, Number: 2}, {Repo: bad, Number: 1}}
	got, err := f.GetMany(ctx, refs, forge.FetchOptions{Checks: true})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(got[refs[0]].Err, forge.ErrNotFound) {
		t.Fatalf("missing ref err = %v, want ErrNotFound", got[refs[0]].Err)
	}
	if got[refs[1]].Err != nil || got[refs[1]].Change.Number != 2 {
		t.Fatalf("present ref = %+v", got[refs[1]])
	}
	if got[refs[2]].Err == nil {
		t.Fatal("FailRepo ref has no error")
	}
	rec := f.GetManyRefs()
	if len(rec) != 1 || rec[0][0].Number != 1 || rec[0][2].Number != 9 {
		t.Fatalf("recorded refs not sorted: %+v", rec)
	}

	rl := &forge.RateLimitError{RetryAfter: time.Unix(1, 0)}
	f.SetError("GetMany", rl)
	var target *forge.RateLimitError
	if _, err := f.GetMany(ctx, refs, forge.FetchOptions{Checks: true}); !errors.As(err, &target) {
		t.Fatalf("GetMany err = %v, want RateLimitError", err)
	}

	if f.Calls("ListOpen") != 1 || f.Calls("GetMany") != 2 || f.Calls("Get") != 0 {
		t.Fatalf("calls: ListOpen=%d GetMany=%d Get=%d", f.Calls("ListOpen"), f.Calls("GetMany"), f.Calls("Get"))
	}
}

func TestGate(t *testing.T) {
	r := forge.RepoRef{Host: "h", Owner: "o", Name: "r"}
	f := forgetest.New()
	f.Gate()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.Probe(context.Background(), r)
	}()
	if m := <-f.Entered(); m != "Probe" {
		t.Fatalf("entered %q", m)
	}
	select {
	case <-done:
		t.Fatal("call finished while gated")
	case <-time.After(20 * time.Millisecond):
	}
	f.Release()
	<-done
}

func TestFakeConversations(t *testing.T) {
	ctx := context.Background()
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	bad := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "bad"}
	f := forgetest.New()
	f.SetChanges(r, []forge.Change{change(r, 1, forge.StateOpen, "a"), change(r, 2, forge.StateOpen, "b")})
	f.SetChanges(bad, []forge.Change{change(bad, 1, forge.StateOpen, "a")})
	f.FailRepo(bad, errors.New("boom"))

	want := forge.Conversation{
		ReviewThreads:    []forge.ReviewThread{{ID: "T_1", Path: "a.go"}},
		ThreadsTruncated: true,
	}
	f.SetConversation(forge.ChangeRef{Repo: r, Number: 2}, want)

	refs := []forge.ChangeRef{{Repo: r, Number: 2}, {Repo: r, Number: 1}, {Repo: r, Number: 9}, {Repo: bad, Number: 1}}
	got, err := f.Conversations(ctx, refs)
	if err != nil {
		t.Fatal(err)
	}
	if res := got[refs[0]]; res.Err != nil || !reflect.DeepEqual(res.Conversation, want) {
		t.Fatalf("scripted ref = %+v, want %+v", res, want)
	}
	if res := got[refs[1]]; res.Err != nil || !reflect.DeepEqual(res.Conversation, forge.Conversation{}) {
		t.Fatalf("unscripted existing ref = %+v, want empty conversation", res)
	}
	if res := got[refs[2]]; !errors.Is(res.Err, forge.ErrNotFound) {
		t.Fatalf("missing ref err = %v, want ErrNotFound", res.Err)
	}
	if res := got[refs[3]]; res.Err == nil || errors.Is(res.Err, forge.ErrNotFound) {
		t.Fatalf("FailRepo ref err = %v, want the repo error", res.Err)
	}
	rec := f.ConversationRefs()
	if len(rec) != 1 || rec[0][0].Repo != bad || rec[0][3].Number != 9 {
		t.Fatalf("recorded refs not sorted: %+v", rec)
	}

	f.SetError("Conversations", errors.New("whole call"))
	if _, err := f.Conversations(ctx, refs); err == nil {
		t.Fatal("SetError(Conversations) did not fail the call")
	}
	if n := f.Calls("Conversations"); n != 2 {
		t.Fatalf("Conversations calls = %d, want 2", n)
	}
}

func TestFakeViewer(t *testing.T) {
	ctx := context.Background()
	f := forgetest.New()
	f.SetViewer("octo")
	got, err := f.Viewer(ctx)
	if err != nil || got != "octo" {
		t.Fatalf("Viewer = %q, %v; want octo", got, err)
	}
	f.SetError("Viewer", errors.New("no auth"))
	if _, err := f.Viewer(ctx); err == nil {
		t.Fatal("SetError(Viewer) did not fail the call")
	}
	if n := f.Calls("Viewer"); n != 2 {
		t.Fatalf("Viewer calls = %d, want 2", n)
	}
}

func TestFakeImplementsOptionalProviders(t *testing.T) {
	var p forge.Provider = forgetest.New()
	if _, ok := p.(forge.ConversationProvider); !ok {
		t.Error("Fake does not implement forge.ConversationProvider")
	}
	if _, ok := p.(forge.ViewerProvider); !ok {
		t.Error("Fake does not implement forge.ViewerProvider")
	}
}

func TestFakeConversationsGate(t *testing.T) {
	r := forge.RepoRef{Host: "h", Owner: "o", Name: "r"}
	f := forgetest.New()
	f.SetChanges(r, []forge.Change{change(r, 1, forge.StateOpen, "a")})
	f.Gate()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = f.Conversations(context.Background(), []forge.ChangeRef{{Repo: r, Number: 1}})
	}()
	if m := <-f.Entered(); m != "Conversations" {
		t.Fatalf("entered %q", m)
	}
	select {
	case <-done:
		t.Fatal("call finished while gated")
	case <-time.After(20 * time.Millisecond):
	}
	f.Release()
	<-done
}

func TestFakeGetManyOptions(t *testing.T) {
	ctx := context.Background()
	r := forge.RepoRef{Forge: "github", Host: "github.com", Owner: "o", Name: "r"}
	f := forgetest.New()
	c := change(r, 1, forge.StateOpen, "a")
	c.Checks.Rollup = forge.RollupPass
	f.SetChanges(r, []forge.Change{c})
	refs := []forge.ChangeRef{{Repo: r, Number: 1}}

	full, err := f.GetMany(ctx, refs, forge.FetchOptions{Checks: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := full[refs[0]].Change.Checks.Rollup; got != forge.RollupPass {
		t.Fatalf("checks fetch rollup = %q, want %q", got, forge.RollupPass)
	}
	light, err := f.GetMany(ctx, refs, forge.FetchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := light[refs[0]].Change.Checks; !reflect.DeepEqual(got, forge.Checks{Omitted: true}) {
		t.Fatalf("light fetch checks = %+v, want Omitted only", got)
	}

	want := []forge.FetchOptions{{Checks: true}, {Checks: false}}
	if got := f.GetManyOptions(); !reflect.DeepEqual(got, want) || len(got) != len(f.GetManyRefs()) {
		t.Fatalf("GetManyOptions = %+v, want %+v aligned with refs", got, want)
	}
	if got := f.Capabilities().MaxChecksBatch; got != 20 {
		t.Fatalf("MaxChecksBatch = %d, want 20", got)
	}
}
