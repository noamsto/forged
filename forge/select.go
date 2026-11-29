package forge

import "slices"

// SelectChanges filters by state ("all" keeps everything), orders by number
// descending and truncates to limit.
func SelectChanges(cs []Change, state string, limit int) []Change {
	out := make([]Change, 0, len(cs))
	for _, c := range cs {
		if state == "all" || string(c.State) == state {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b Change) int { return b.Number - a.Number })
	if limit < len(out) {
		out = out[:limit]
	}
	return out
}
