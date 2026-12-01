package github

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/noamsto/forged/forge"
)

var _ forge.ActionsProvider = (*Provider)(nil)

const commitRollup = `oid statusCheckRollup{` + rollupSelection + `}`

const refChecksQuery = `query($o:String!,$n:String!,$e:String!){repository(owner:$o,name:$n){object(expression:$e){__typename ` +
	`...on Commit{` + commitRollup + `} ` +
	`...on Tag{target{__typename ...on Commit{` + commitRollup + `}}}}}}`

type wireRefCommit struct {
	Typename          string      `json:"__typename"`
	Oid               string      `json:"oid"`
	StatusCheckRollup *wireRollup `json:"statusCheckRollup"`
}

type wireRefObject struct {
	wireRefCommit
	Target *wireRefCommit `json:"target"`
}

// RefChecks reads the check rollup of the commit a branch, tag or SHA names.
func (p *Provider) RefChecks(ctx context.Context, r forge.RepoRef, ref string) (forge.RefChecks, error) {
	resp, err := p.post(ctx, refChecksQuery, map[string]any{"o": r.Owner, "n": r.Name, "e": ref})
	if err != nil {
		return forge.RefChecks{}, err
	}
	if err := firstError(resp.Errors); err != nil {
		return forge.RefChecks{}, err
	}
	var data struct {
		Repository *struct {
			Object *wireRefObject `json:"object"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(resp.Data, &data); err != nil {
		return forge.RefChecks{}, fmt.Errorf("graphql: parse ref checks: %w", err)
	}
	if data.Repository == nil || data.Repository.Object == nil {
		return forge.RefChecks{}, fmt.Errorf("%w: ref %q", forge.ErrNotFound, ref)
	}
	obj := data.Repository.Object
	commit := obj.wireRefCommit
	if obj.Typename == "Tag" {
		if obj.Target == nil {
			return forge.RefChecks{}, fmt.Errorf("%w: ref %q", forge.ErrNotFound, ref)
		}
		commit = *obj.Target
	}
	if commit.Typename != "Commit" {
		return forge.RefChecks{}, fmt.Errorf("%w: ref %q is not a commit", forge.ErrNotFound, ref)
	}
	return forge.RefChecks{Repo: r, Ref: ref, SHA: commit.Oid, Checks: mapChecks(commit.StatusCheckRollup)}, nil
}
