package github

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/noamsto/forged/forge"
)

// repoGroup is one repository's slice of a batch: the PR numbers selected under
// a single aliased repository(...) block.
type repoGroup struct {
	Repo    forge.RepoRef
	Numbers []int
}

// chunkRefs groups refs by repo (sorted by repo string, numbers sorted and
// deduplicated) and packs them into chunks of at most max selections. A repo's
// numbers may straddle two chunks.
func chunkRefs(refs []forge.ChangeRef, max int) [][]repoGroup {
	byRepo := map[forge.RepoRef][]int{}
	for _, r := range refs {
		byRepo[r.Repo] = append(byRepo[r.Repo], r.Number)
	}
	repos := make([]forge.RepoRef, 0, len(byRepo))
	for r := range byRepo {
		repos = append(repos, r)
	}
	slices.SortFunc(repos, func(a, b forge.RepoRef) int { return cmp.Compare(a.String(), b.String()) })

	var chunks [][]repoGroup
	var cur []repoGroup
	room := max
	for _, repo := range repos {
		ns := slices.Compact(slices.Sorted(slices.Values(byRepo[repo])))
		for len(ns) > 0 {
			if room == 0 {
				chunks = append(chunks, cur)
				cur, room = nil, max
			}
			take := min(room, len(ns))
			cur = append(cur, repoGroup{Repo: repo, Numbers: ns[:take]})
			ns = ns[take:]
			room -= take
		}
	}
	if len(cur) > 0 {
		chunks = append(chunks, cur)
	}
	return chunks
}

// buildBatchQuery aliases one repository block per group, each holding one
// aliased PR lookup per number selecting fields. Owner and name travel as
// variables, so nothing ref-derived is spliced into the query text; numbers
// are ints.
func buildBatchQuery(groups []repoGroup, fields string) (string, map[string]any) {
	vars := make(map[string]any, 2*len(groups))
	var decl, body strings.Builder
	for i, g := range groups {
		if i > 0 {
			decl.WriteByte(',')
		}
		fmt.Fprintf(&decl, "$o%d:String!,$n%d:String!", i, i)
		vars[fmt.Sprintf("o%d", i)] = g.Repo.Owner
		vars[fmt.Sprintf("n%d", i)] = g.Repo.Name
		fmt.Fprintf(&body, "r%d:repository(owner:$o%d,name:$n%d){", i, i, i)
		for _, n := range g.Numbers {
			fmt.Fprintf(&body, "pr%d:pullRequest(number:%d){%s}", n, n, fields)
		}
		body.WriteByte('}')
	}
	return "query(" + decl.String() + "){" + body.String() + "}", vars
}

// GetMany resolves refs in as few requests as the chunk cap allows. Every ref
// is present in the result; failures are per ref, so the error is always nil.
func (p *Provider) GetMany(ctx context.Context, refs []forge.ChangeRef, o forge.FetchOptions) (map[forge.ChangeRef]forge.Fetched, error) {
	out := make(map[forge.ChangeRef]forge.Fetched, len(refs))
	valid := make([]forge.ChangeRef, 0, len(refs))
	for _, r := range refs {
		if r.Number < 1 || r.Number > math.MaxInt32 {
			out[r] = forge.Fetched{Err: forge.ErrNotFound}
			continue
		}
		valid = append(valid, r)
	}
	fields, size, mapOne := lightFields, maxBatch, mapLightChange
	if o.Checks {
		fields, size, mapOne = changeFields, maxChecksBatch, mapChange
	}
	for _, chunk := range chunkRefs(valid, size) {
		p.fetchChunk(ctx, chunk, fields, func(ref forge.ChangeRef, raw json.RawMessage, err error) {
			if err != nil {
				out[ref] = forge.Fetched{Err: err}
				return
			}
			var w wirePR
			if err := json.Unmarshal(raw, &w); err != nil {
				out[ref] = forge.Fetched{Err: fmt.Errorf("graphql: parse %s#%d: %w", ref.Repo, ref.Number, err)}
				return
			}
			out[ref] = forge.Fetched{Change: mapOne(ref.Repo, w)}
		})
	}
	return out, nil
}

// fetchChunk posts one batch selecting fields and calls set exactly once per
// ref in the chunk, with the ref's raw node or the reason it failed.
func (p *Provider) fetchChunk(ctx context.Context, chunk []repoGroup, fields string, set func(ref forge.ChangeRef, raw json.RawMessage, err error)) {
	failAll := func(err error) {
		for _, g := range chunk {
			for _, n := range g.Numbers {
				set(forge.ChangeRef{Repo: g.Repo, Number: n}, nil, err)
			}
		}
	}

	query, vars := buildBatchQuery(chunk, fields)
	resp, err := p.post(ctx, query, vars)
	if err != nil {
		failAll(err)
		return
	}
	var data map[string]json.RawMessage
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &data); err != nil {
			failAll(fmt.Errorf("graphql: parse data: %w", err))
			return
		}
	}
	if len(data) == 0 {
		err := firstError(resp.Errors)
		if err == nil {
			err = errors.New("graphql: empty response")
		}
		failAll(err)
		return
	}

	for i, g := range chunk {
		alias := fmt.Sprintf("r%d", i)
		failGroup := func(err error) {
			for _, n := range g.Numbers {
				set(forge.ChangeRef{Repo: g.Repo, Number: n}, nil, err)
			}
		}
		block := data[alias]
		if len(block) == 0 || string(block) == "null" {
			failGroup(fmt.Errorf("graphql: %s: %s", g.Repo, repoErrorMessage(resp.Errors, alias)))
			continue
		}
		var prs map[string]json.RawMessage
		if err := json.Unmarshal(block, &prs); err != nil {
			failGroup(fmt.Errorf("graphql: parse %s: %w", g.Repo, err))
			continue
		}
		for _, n := range g.Numbers {
			ref := forge.ChangeRef{Repo: g.Repo, Number: n}
			prAlias := fmt.Sprintf("pr%d", n)
			raw := prs[prAlias]
			if err := refError(resp.Errors, alias, prAlias, len(raw) == 0 || string(raw) == "null"); err != nil {
				set(ref, nil, err)
				continue
			}
			set(ref, raw, nil)
		}
	}
}

// repoErrorMessage prefers an error scoped to the repository alias itself; an
// error without a path is the fallback.
func repoErrorMessage(errs []gqlError, alias string) string {
	var unscoped string
	for _, e := range errs {
		switch {
		case len(e.Path) == 1 && e.Path[0] == alias:
			return e.Message
		case len(e.Path) == 0 && unscoped == "":
			unscoped = e.Message
		}
	}
	return cmp.Or(unscoped, "repository not resolved")
}

// refError reports why one aliased pull request failed. A null node is
// ErrNotFound only when GraphQL said NOT_FOUND for exactly that alias; any other
// error under the alias fails the ref, since a partly-null node would otherwise
// be stored as real data.
func refError(errs []gqlError, repoAlias, prAlias string, null bool) error {
	var first *gqlError
	for i, e := range errs {
		if len(e.Path) < 2 || e.Path[0] != repoAlias || e.Path[1] != prAlias {
			continue
		}
		if null && len(e.Path) == 2 && e.Type == "NOT_FOUND" {
			return fmt.Errorf("%w: %s", forge.ErrNotFound, e.Message)
		}
		if first == nil {
			first = &errs[i]
		}
	}
	switch {
	case first != nil:
		return fmt.Errorf("graphql: %s", first.Message)
	case null:
		return errors.New("graphql: pull request not resolved")
	}
	return nil
}
