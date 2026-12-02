package github

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

const (
	// commitsChunk matches conversationChunk: like a conversation, every commit
	// carries a nested authors connection, so the cost per selection is far
	// above a metadata selection and the chunk stays small.
	commitsChunk = 5

	// commitsFields is the commits selection gh itself sends (cli/cli
	// api/query_builder.go), so forged's answer is gh's answer. gh's own literal,
	// for the record:
	//
	//	commits(first: 100){nodes{commit{oid messageHeadline messageBody committedDate authoredDate authors(first: 100){nodes{name email user{id login}}}}}}
	//
	// forged sends the same fields, with GraphQL-insignificant whitespace
	// dropped. The 100 is GitHub's cap, written into the query: forged adds no
	// cap, no truncation flag and no reordering of its own, so whatever GitHub
	// answers arrives whole and in its order
	// (TestCommitsServesEveryNodeTheResponseCarries).
	commitsFields = `commits(first:100){nodes{commit{oid messageHeadline messageBody committedDate authoredDate authors(first:100){nodes{name email user{id login}}}}}}`
)

var _ forge.CommitsProvider = (*Provider)(nil)

// wireCommits is one pull request node under the commits selection. It is its
// own type, not wirePR: that one selects commits(last:1) only to reach the
// status rollup of the head commit, a different shape of the same connection.
type wireCommits struct {
	Commits struct {
		Nodes []struct {
			Commit *wireCommit `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

type wireCommit struct {
	OID             string    `json:"oid"`
	MessageHeadline string    `json:"messageHeadline"`
	MessageBody     string    `json:"messageBody"`
	CommittedDate   time.Time `json:"committedDate"`
	AuthoredDate    time.Time `json:"authoredDate"`
	Authors         struct {
		Nodes []struct {
			Name  string `json:"name"`
			Email string `json:"email"`
			User  *struct {
				ID    string `json:"id"`
				Login string `json:"login"`
			} `json:"user"`
		} `json:"nodes"`
	} `json:"authors"`
}

// mapCommits flattens the wire shape into the read model. A commit whose user
// GitHub could not resolve has an empty ID and login but keeps the name and
// email from the git signature; a null commit node carries nothing at all, so
// it is dropped rather than served as an empty row.
func mapCommits(w wireCommits) []forge.Commit {
	out := make([]forge.Commit, 0, len(w.Commits.Nodes))
	for _, n := range w.Commits.Nodes {
		if n.Commit == nil {
			continue
		}
		c := forge.Commit{
			OID:             n.Commit.OID,
			MessageHeadline: n.Commit.MessageHeadline,
			MessageBody:     n.Commit.MessageBody,
			CommittedDate:   n.Commit.CommittedDate,
			AuthoredDate:    n.Commit.AuthoredDate,
			Authors:         make([]forge.CommitAuthor, 0, len(n.Commit.Authors.Nodes)),
		}
		for _, a := range n.Commit.Authors.Nodes {
			ca := forge.CommitAuthor{Name: a.Name, Email: a.Email}
			if a.User != nil {
				ca.ID, ca.Login = a.User.ID, a.User.Login
			}
			c.Authors = append(c.Authors, ca)
		}
		out = append(out, c)
	}
	return out
}

// Commits reads the commit list of every ref in chunks of commitsChunk, a few
// chunks at a time like Conversations. Every ref is present in the result;
// failures are per ref, so the error is always nil.
func (p *Provider) Commits(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.CommitsResult, error) {
	out := make(map[forge.ChangeRef]forge.CommitsResult, len(refs))
	valid := make([]forge.ChangeRef, 0, len(refs))
	for _, r := range refs {
		if r.Number < 1 || r.Number > math.MaxInt32 {
			out[r] = forge.CommitsResult{Err: forge.ErrNotFound}
			continue
		}
		valid = append(valid, r)
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, conversationConcurrency)
	)
	for _, chunk := range chunkRefs(valid, commitsChunk) {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			got := make(map[forge.ChangeRef]forge.CommitsResult, commitsChunk)
			p.fetchChunk(ctx, chunk, commitsFields, func(ref forge.ChangeRef, raw json.RawMessage, err error) {
				if err != nil {
					got[ref] = forge.CommitsResult{Err: err}
					return
				}
				var w wireCommits
				if err := json.Unmarshal(raw, &w); err != nil {
					got[ref] = forge.CommitsResult{Err: fmt.Errorf("graphql: parse %s#%d: %w", ref.Repo, ref.Number, err)}
					return
				}
				got[ref] = forge.CommitsResult{Commits: mapCommits(w)}
			})
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(out, got)
		}()
	}
	wg.Wait()
	return out, nil
}
