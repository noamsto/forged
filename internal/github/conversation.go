package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

const (
	// Nested connections multiply GraphQL cost, so conversation chunks are far
	// smaller than metadata chunks.
	conversationChunk       = 5
	conversationConcurrency = 4

	actorFields   = `author{__typename login ...on User{id name}}`
	commentFields = `id ` + actorFields + ` authorAssociation body url createdAt updatedAt`

	conversationFields = `reviewThreads(first:100){pageInfo{hasNextPage} nodes{id isResolved isOutdated path line startLine resolvedBy{login} ` +
		`comments(first:50){pageInfo{hasNextPage} nodes{` + commentFields + `}}}} ` +
		`comments(first:100){pageInfo{hasNextPage} nodes{` + commentFields + `}} ` +
		`reviews(first:100){pageInfo{hasNextPage} nodes{id ` + actorFields + ` state body submittedAt authorAssociation commit{oid}}}`
)

var (
	_ forge.ConversationProvider = (*Provider)(nil)
	_ forge.ViewerProvider       = (*Provider)(nil)
)

type wireComment struct {
	ID                string     `json:"id"`
	Author            *wireActor `json:"author"`
	AuthorAssociation string     `json:"authorAssociation"`
	Body              string     `json:"body"`
	URL               string     `json:"url"`
	CreatedAt         time.Time  `json:"createdAt"`
	UpdatedAt         time.Time  `json:"updatedAt"`
}

type wireComments struct {
	PageInfo pageInfo      `json:"pageInfo"`
	Nodes    []wireComment `json:"nodes"`
}

type wireConversation struct {
	ReviewThreads struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			ID         string `json:"id"`
			IsResolved bool   `json:"isResolved"`
			IsOutdated bool   `json:"isOutdated"`
			Path       string `json:"path"`
			Line       *int   `json:"line"`
			StartLine  *int   `json:"startLine"`
			ResolvedBy *struct {
				Login string `json:"login"`
			} `json:"resolvedBy"`
			Comments wireComments `json:"comments"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Comments wireComments `json:"comments"`
	Reviews  struct {
		PageInfo pageInfo `json:"pageInfo"`
		Nodes    []struct {
			ID                string     `json:"id"`
			Author            *wireActor `json:"author"`
			State             string     `json:"state"`
			Body              string     `json:"body"`
			SubmittedAt       time.Time  `json:"submittedAt"`
			AuthorAssociation string     `json:"authorAssociation"`
			Commit            *struct {
				Oid string `json:"oid"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"reviews"`
}

func mapComments(nodes []wireComment) []forge.Comment {
	out := make([]forge.Comment, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, forge.Comment{
			ID:                n.ID,
			Author:            mapActor(n.Author),
			Body:              n.Body,
			URL:               n.URL,
			CreatedAt:         n.CreatedAt,
			UpdatedAt:         n.UpdatedAt,
			AuthorAssociation: n.AuthorAssociation,
		})
	}
	return out
}

func mapConversation(w wireConversation) forge.Conversation {
	c := forge.Conversation{
		ReviewThreads:     make([]forge.ReviewThread, 0, len(w.ReviewThreads.Nodes)),
		Comments:          mapComments(w.Comments.Nodes),
		Reviews:           make([]forge.Review, 0, len(w.Reviews.Nodes)),
		ThreadsTruncated:  w.ReviewThreads.PageInfo.HasNextPage,
		CommentsTruncated: w.Comments.PageInfo.HasNextPage,
		ReviewsTruncated:  w.Reviews.PageInfo.HasNextPage,
	}
	for _, t := range w.ReviewThreads.Nodes {
		rt := forge.ReviewThread{
			ID:                t.ID,
			Resolved:          t.IsResolved,
			Outdated:          t.IsOutdated,
			Path:              t.Path,
			Comments:          mapComments(t.Comments.Nodes),
			CommentsTruncated: t.Comments.PageInfo.HasNextPage,
		}
		if t.Line != nil {
			rt.Line = *t.Line
		}
		if t.StartLine != nil {
			rt.StartLine = *t.StartLine
		}
		if t.ResolvedBy != nil {
			rt.ResolvedBy = &forge.Actor{Login: t.ResolvedBy.Login}
		}
		c.ReviewThreads = append(c.ReviewThreads, rt)
	}
	for _, r := range w.Reviews.Nodes {
		rv := forge.Review{
			ID:                r.ID,
			Author:            mapActor(r.Author),
			State:             strings.ToLower(r.State),
			Body:              r.Body,
			SubmittedAt:       r.SubmittedAt,
			AuthorAssociation: r.AuthorAssociation,
		}
		if r.Commit != nil {
			rv.CommitOID = r.Commit.Oid
		}
		c.Reviews = append(c.Reviews, rv)
	}
	return c
}

// Conversations reads the discussion of every ref in chunks of
// conversationChunk, a few chunks at a time. Every ref is present in the
// result; failures are per ref, so the error is always nil.
func (p *Provider) Conversations(ctx context.Context, refs []forge.ChangeRef) (map[forge.ChangeRef]forge.ConversationResult, error) {
	out := make(map[forge.ChangeRef]forge.ConversationResult, len(refs))
	valid := make([]forge.ChangeRef, 0, len(refs))
	for _, r := range refs {
		if r.Number < 1 || r.Number > math.MaxInt32 {
			out[r] = forge.ConversationResult{Err: forge.ErrNotFound}
			continue
		}
		valid = append(valid, r)
	}

	var (
		mu  sync.Mutex
		wg  sync.WaitGroup
		sem = make(chan struct{}, conversationConcurrency)
	)
	for _, chunk := range chunkRefs(valid, conversationChunk) {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			got := make(map[forge.ChangeRef]forge.ConversationResult, conversationChunk)
			p.fetchChunk(ctx, chunk, conversationFields, func(ref forge.ChangeRef, raw json.RawMessage, err error) {
				if err != nil {
					got[ref] = forge.ConversationResult{Err: err}
					return
				}
				var w wireConversation
				if err := json.Unmarshal(raw, &w); err != nil {
					got[ref] = forge.ConversationResult{Err: fmt.Errorf("graphql: parse %s#%d: %w", ref.Repo, ref.Number, err)}
					return
				}
				got[ref] = forge.ConversationResult{Conversation: mapConversation(w)}
			})
			mu.Lock()
			defer mu.Unlock()
			maps.Copy(out, got)
		}()
	}
	wg.Wait()
	return out, nil
}

// Viewer returns the login of the authenticated user.
func (p *Provider) Viewer(ctx context.Context) (string, error) {
	resp, err := p.post(ctx, "query{viewer{login}}", map[string]any{})
	if err != nil {
		return "", err
	}
	var data struct {
		Viewer *struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	if len(resp.Data) > 0 {
		if err := json.Unmarshal(resp.Data, &data); err != nil {
			return "", fmt.Errorf("graphql: parse viewer: %w", err)
		}
	}
	if data.Viewer == nil || data.Viewer.Login == "" {
		if err := firstError(resp.Errors); err != nil {
			return "", err
		}
		return "", errors.New("graphql: viewer login is empty")
	}
	return data.Viewer.Login, nil
}
