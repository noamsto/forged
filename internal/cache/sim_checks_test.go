package cache

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/forged/internal/forgetest"
)

func init() {
	simPickerOpts = func(o ReadOpts) ReadOpts {
		o.Checks = true
		return o
	}
	// Lists select no rollup on this branch; only GetMany calls that asked for checks do.
	simRollupNodes = func(f *forgetest.Fake, _ int) int {
		n := 0
		opts := f.GetManyOptions()
		for i, refs := range f.GetManyRefs() {
			if opts[i].Checks {
				n += len(refs)
			}
		}
		return n
	}
}

// Bounds come from the observed run (merged 30, closed 18, total 886, rollup 3678)
// with modest headroom; the base run is 145/87 branch polls, 1148 calls, 4368 rollup nodes.
func TestSimSteadyLoadAfterBounds(t *testing.T) {
	res := simRun(t)

	byBranch := res.calls["ByBranch"]
	if got := byBranch["branch-merged"]; got > 40 {
		t.Errorf("ByBranch branch-merged = %d, want <= 40 (dormant after the first lookups)", got)
	}
	if got := byBranch["branch-closed"]; got > 28 {
		t.Errorf("ByBranch branch-closed = %d, want <= 28 (dormant after the first lookups)", got)
	}

	total := res.getManyCalls
	for m, byClass := range res.calls {
		if m == "GetMany" {
			continue
		}
		for _, n := range byClass {
			total += n
		}
	}
	if total >= 1148 {
		t.Errorf("total upstream calls = %d, want < 1148 (base)", total)
	}
	if res.rollupNodes >= 4368 {
		t.Errorf("rollup nodes = %d, want < 4368 (base)", res.rollupNodes)
	}
}

// With no reader asking for checks, nothing may select a rollup.
func TestSimSteadyLoadNoChecksReaders(t *testing.T) {
	prev := simPickerOpts
	simPickerOpts = func(o ReadOpts) ReadOpts { return o }
	t.Cleanup(func() { simPickerOpts = prev })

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
	fmt.Fprintf(&b, "%-10s %-16s %8d\n", "getmany", "calls", res.getManyCalls)
	fmt.Fprintf(&b, "%-10s %-16s %8d\n", "total", "upstream calls", total)
	fmt.Fprintf(&b, "%-10s %-16s %8d\n", "rollup", "PR nodes", res.rollupNodes)
	t.Log(b.String())

	if total >= 1148 {
		t.Errorf("total upstream calls = %d, want < 1148 (base)", total)
	}
	if res.rollupNodes != 0 {
		t.Errorf("rollup nodes = %d, want 0", res.rollupNodes)
	}
}
