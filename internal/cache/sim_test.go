package cache

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/forged/forge"
	"github.com/noamsto/forged/internal/clock"
	"github.com/noamsto/forged/internal/forgetest"
)

// simPickerOpts shapes the options of the picker's RepoOpen read; the base
// semantics select nothing extra.
var simPickerOpts = func(o ReadOpts) ReadOpts { return o }

// simRollupNodes counts the PR nodes that selected the check rollup; on the
// base every list node and every GetMany ref does.
var simRollupNodes = func(f *forgetest.Fake, listNodes int) int {
	n := listNodes
	for _, refs := range f.GetManyRefs() {
		n += len(refs)
	}
	return n
}

// simProvider embeds the Fake so GetMany is promoted unchanged, and attributes
// list and probe calls to key classes.
type simProvider struct {
	*forgetest.Fake
	mu        sync.Mutex
	calls     map[string]map[string]int
	listNodes int
}

func (p *simProvider) record(method, class string, nodes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls[method] == nil {
		p.calls[method] = map[string]int{}
	}
	p.calls[method][class]++
	p.listNodes += nodes
}

func (p *simProvider) ListOpen(ctx context.Context, r forge.RepoRef) ([]forge.Change, error) {
	got, err := p.Fake.ListOpen(ctx, r)
	p.record("ListOpen", "repo-open", len(got))
	return got, err
}

func (p *simProvider) ByBranch(ctx context.Context, r forge.RepoRef, branch string) ([]forge.Change, error) {
	got, err := p.Fake.ByBranch(ctx, r, branch)
	p.record("ByBranch", simBranchClass(branch), len(got))
	return got, err
}

func (p *simProvider) Search(ctx context.Context, q string, limit int) ([]forge.Change, error) {
	got, err := p.Fake.Search(ctx, q, limit)
	p.record("Search", "query", len(got))
	return got, err
}

func (p *simProvider) Probe(ctx context.Context, r forge.RepoRef) (forge.ProbeResult, error) {
	got, err := p.Fake.Probe(ctx, r)
	p.record("Probe", "repo", 0)
	return got, err
}

func simBranchClass(branch string) string {
	switch branch[0] {
	case 'b':
		return "branch-open"
	case 'm':
		return "branch-merged"
	case 'c':
		return "branch-closed"
	}
	return "branch-nopr"
}

func simPRClass(n int) string {
	switch {
	case n == 3 || n == 4:
		return "hot-pr"
	case n <= 30:
		return "open-pr"
	case n <= 45:
		return "merged-pr"
	}
	return "closed-pr"
}

type simResult struct {
	calls        map[string]map[string]int
	getManyCalls int
	rollupNodes  int
}

func simQuiesce(t *testing.T, c *Cache) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		idle := len(c.refreshing) == 0
		c.mu.Unlock()
		if idle && c.Stats().Inflight == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("cache did not quiesce")
		}
		runtime.Gosched()
	}
}

func simRun(t *testing.T) simResult {
	t.Helper()
	ctx := context.Background()
	clk := clock.NewFake(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	fake := forgetest.New()
	sp := &simProvider{Fake: fake, calls: map[string]map[string]int{}}
	o := DefaultOptions()
	o.Clock = clk
	o.BatchWindow = 0
	c := New(map[string]forge.Provider{provKey: sp}, o)

	var changes []forge.Change
	for i := 1; i <= 30; i++ {
		changes = append(changes, withBranch(openChange(repoA, i), fmt.Sprintf("b%d", i)))
	}
	for i := 1; i <= 5; i++ {
		changes = append(changes, withBranch(withState(openChange(repoA, 40+i), forge.StateMerged), fmt.Sprintf("m%d", i)))
	}
	for i := 1; i <= 3; i++ {
		changes = append(changes, withBranch(withState(openChange(repoA, 45+i), forge.StateClosed), fmt.Sprintf("c%d", i)))
	}
	for _, i := range []int{2, 3} {
		changes[i] = withRollup(changes[i], forge.RollupPending)
	}
	fake.SetChanges(repoA, changes)
	fake.SetProbe(repoA, true)

	read := func(k forge.Key, ro ReadOpts) {
		t.Helper()
		if _, err := c.Read(ctx, k, ro); err != nil {
			t.Fatalf("read %s: %v", k, err)
		}
		simQuiesce(t, c)
	}
	tick := func() {
		c.Tick(ctx)
		simQuiesce(t, c)
	}

	// Rollup pass: the picker lists, then every open PR is read by key.
	read(forge.RepoOpen(repoA), simPickerOpts(ReadOpts{}))
	for i := 1; i <= 30; i++ {
		read(forge.ChangeKey(repoA, i), ReadOpts{})
	}

	var background []string
	for i := 2; i <= 6; i++ {
		background = append(background, fmt.Sprintf("b%d", i))
	}
	for i := 1; i <= 5; i++ {
		background = append(background, fmt.Sprintf("m%d", i), fmt.Sprintf("n%d", i))
	}
	for i := 1; i <= 3; i++ {
		background = append(background, fmt.Sprintf("c%d", i))
	}

	for s := 1; s <= 3600; s++ {
		clk.Advance(time.Second)
		if s%300 == 0 {
			bumped := slices.Clone(changes)
			bumped[1].Title = fmt.Sprintf("change %d", s)
			bumped[1].UpdatedAt = clk.Now()
			fake.SetChanges(repoA, bumped)
		}
		tick()
		if s%5 == 0 {
			read(forge.ByBranch(repoA, "b1"), ReadOpts{})
			read(forge.ByBranch(repoA, "nA"), ReadOpts{})
			read(forge.ChangeKey(repoA, 3), ReadOpts{})
			read(forge.ChangeKey(repoA, 4), simPickerOpts(ReadOpts{}))
		}
		if s%540 == 0 {
			for _, b := range background {
				read(forge.ByBranch(repoA, b), ReadOpts{})
			}
		}
		if s%15 == 0 {
			read(forge.RepoOpen(repoA), simPickerOpts(ReadOpts{}))
		}
	}

	sp.mu.Lock()
	defer sp.mu.Unlock()
	res := simResult{calls: map[string]map[string]int{}, rollupNodes: simRollupNodes(fake, sp.listNodes), getManyCalls: fake.Calls("GetMany")}
	for m, byClass := range sp.calls {
		res.calls[m] = map[string]int{}
		for cl, n := range byClass {
			res.calls[m][cl] = n
		}
	}
	res.calls["GetMany"] = map[string]int{"hot-pr": 0, "open-pr": 0, "merged-pr": 0, "closed-pr": 0}
	for _, refs := range fake.GetManyRefs() {
		for _, ref := range refs {
			res.calls["GetMany"][simPRClass(ref.Number)]++
		}
	}
	return res
}

func TestSimSteadyLoad(t *testing.T) {
	res := simRun(t)

	var b strings.Builder
	fmt.Fprintf(&b, "\n%-10s %-16s %8s\n", "method", "class", "calls")
	total := res.getManyCalls
	for _, m := range slices.Sorted(maps.Keys(res.calls)) {
		for _, cl := range slices.Sorted(maps.Keys(res.calls[m])) {
			n := res.calls[m][cl]
			note := ""
			if m == "GetMany" {
				note = " (refs)"
			} else {
				total += n
			}
			fmt.Fprintf(&b, "%-10s %-16s %8d%s\n", m, cl, n, note)
		}
	}
	fmt.Fprintf(&b, "%-10s %-16s %8d\n", "total", "upstream calls", total)
	fmt.Fprintf(&b, "%-10s %-16s %8d\n", "rollup", "PR nodes", res.rollupNodes)
	t.Log(b.String())
}
