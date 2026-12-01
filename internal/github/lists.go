package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/noamsto/forged/forge"
)

const (
	// A page stays at 1 GraphQL point (GitHub counts each nested connection once
	// per node; see cost_test.go), and 20 leaves room for one more nested
	// connection in lightFields.
	listPageSize = 30
	byBranchPage = 20

	listCap      = 1000
	byBranchSize = 100

	defaultSearchLimit = 30
	maxSearchLimit     = 100
)

var listQuery = `query($o:String!,$n:String!,$c:String){repository(owner:$o,name:$n){` +
	`pullRequests(states:OPEN,first:` + strconv.Itoa(listPageSize) + `,after:$c,orderBy:{field:CREATED_AT,direction:DESC}){` +
	`pageInfo{hasNextPage endCursor} nodes{` + lightFields + `}}}}`

var byBranchQuery = `query($o:String!,$n:String!,$b:String!,$c:String){repository(owner:$o,name:$n){` +
	`pullRequests(headRefName:$b,first:` + strconv.Itoa(byBranchPage) + `,after:$c,states:[OPEN,CLOSED,MERGED],orderBy:{field:CREATED_AT,direction:DESC}){` +
	`pageInfo{hasNextPage endCursor} nodes{` + lightFields + `}}}}`

const searchQuery = `query($q:String!,$n:Int!){search(query:$q,type:ISSUE,first:$n){nodes{...on PullRequest{` +
	lightFields + `}}}}`

type pullRequests struct {
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []wirePR `json:"nodes"`
}

// repoPullRequests decodes a response shaped {repository{pullRequests{...}}}.
func repoPullRequests(resp gqlResponse) (pullRequests, error) {
	var data struct {
		Repository *struct {
			PullRequests pullRequests `json:"pullRequests"`
		} `json:"repository"`
	}
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &data); err != nil {
			return pullRequests{}, fmt.Errorf("graphql: parse data: %w", err)
		}
	}
	if err := firstError(resp.Errors); err != nil {
		return pullRequests{}, err
	}
	if data.Repository == nil {
		return pullRequests{}, fmt.Errorf("%w: repository", forge.ErrNotFound)
	}
	return data.Repository.PullRequests, nil
}

// mapAll rejects null nodes (they decode with Number 0): a list with holes
// must not be cached as complete.
func mapAll(repo forge.RepoRef, nodes []wirePR) ([]forge.Change, error) {
	changes := make([]forge.Change, 0, len(nodes))
	for _, w := range nodes {
		if w.Number == 0 {
			return nil, errors.New("graphql: null pull request node")
		}
		changes = append(changes, mapLightChange(repo, w))
	}
	return changes, nil
}

func (p *Provider) ListOpen(ctx context.Context, r forge.RepoRef) ([]forge.Change, error) {
	var changes []forge.Change
	vars := map[string]any{"o": r.Owner, "n": r.Name}
	for len(changes) < listCap {
		resp, err := p.post(ctx, listQuery, vars)
		if err != nil {
			return nil, err
		}
		page, err := repoPullRequests(resp)
		if err != nil {
			return nil, err
		}
		nodes, err := mapAll(r, page.Nodes)
		if err != nil {
			return nil, err
		}
		changes = append(changes, nodes...)
		if !page.PageInfo.HasNextPage {
			break
		}
		vars["c"] = page.PageInfo.EndCursor
	}
	changes = changes[:min(len(changes), listCap)]
	slices.SortFunc(changes, func(a, b forge.Change) int { return b.Number - a.Number })
	return changes, nil
}

func (p *Provider) ByBranch(ctx context.Context, r forge.RepoRef, branch string) ([]forge.Change, error) {
	var changes []forge.Change
	vars := map[string]any{"o": r.Owner, "n": r.Name, "b": branch}
	for {
		resp, err := p.post(ctx, byBranchQuery, vars)
		if err != nil {
			return nil, err
		}
		page, err := repoPullRequests(resp)
		if err != nil {
			return nil, err
		}
		nodes, err := mapAll(r, page.Nodes)
		if err != nil {
			return nil, err
		}
		changes = append(changes, nodes...)
		if !page.PageInfo.HasNextPage || len(changes) >= byBranchSize {
			break
		}
		vars["c"] = page.PageInfo.EndCursor
	}
	return changes[:min(len(changes), byBranchSize)], nil
}

func clampLimit(limit int) int {
	if limit == 0 {
		return defaultSearchLimit
	}
	return min(max(limit, 1), maxSearchLimit)
}

// Search skips nodes that are not pull requests (they decode as empty objects).
func (p *Provider) Search(ctx context.Context, query string, limit int) ([]forge.Change, error) {
	resp, err := p.post(ctx, searchQuery, map[string]any{"q": query, "n": clampLimit(limit)})
	if err != nil {
		return nil, err
	}
	if err := firstError(resp.Errors); err != nil {
		return nil, err
	}
	var data struct {
		Search struct {
			Nodes []wirePR `json:"nodes"`
		} `json:"search"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return nil, fmt.Errorf("graphql: parse data: %w", err)
	}
	var changes []forge.Change
	for _, w := range data.Search.Nodes {
		if w.Number == 0 {
			continue
		}
		repo, err := repoFromURL(w.URL)
		if err != nil {
			return nil, err
		}
		changes = append(changes, mapLightChange(repo, w))
	}
	return changes, nil
}
