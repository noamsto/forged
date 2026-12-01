// Package github implements forge.Provider for GitHub over GraphQL (batched
// reads, lists, search) and REST (conditional probe).
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/noamsto/forged/forge"
)

const (
	defaultGraphQLURL = "https://api.github.com/graphql"
	defaultRESTURL    = "https://api.github.com"
	maxBatch          = 50
	maxChecksBatch    = 20
	maxErrBody        = 200
)

type Options struct {
	GraphQLURL, RESTURL string
	HTTPClient          *http.Client
	Token               func(context.Context) (string, error)
}

const (
	defaultTimeout    = 30 * time.Second
	defaultRetryAfter = time.Minute
)

type Provider struct {
	graphqlURL  string
	restURL     string
	client      *http.Client
	probeClient *http.Client

	probedMu sync.Mutex
	probed   map[forge.RepoRef]struct{}

	// budgetMu guards both slots. Each is written only by its own transport:
	// X-RateLimit-Resource is not trusted to route a response to a slot.
	budgetMu      sync.Mutex
	budget        forge.Budget
	hasBudget     bool
	restBudget    forge.Budget
	hasRESTBudget bool
}

var _ forge.Provider = (*Provider)(nil)
var _ forge.BudgetProvider = (*Provider)(nil)
var _ forge.RESTBudgetProvider = (*Provider)(nil)

func New(o Options) *Provider {
	if o.GraphQLURL == "" {
		o.GraphQLURL = defaultGraphQLURL
	}
	if o.RESTURL == "" {
		o.RESTURL = defaultRESTURL
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: defaultTimeout}
	}
	if o.Token == nil {
		o.Token = TokenFromEnvOrGh
	}
	client := *o.HTTPClient
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	tokens := &tokenCache{fetch: o.Token}
	client.Transport = &authTransport{base: base, tokens: tokens}
	return &Provider{
		graphqlURL:  o.GraphQLURL,
		restURL:     o.RESTURL,
		client:      &client,
		probeClient: probeClient(&client, base, tokens),
		probed:      map[forge.RepoRef]struct{}{},
	}
}

func (p *Provider) Capabilities() forge.Capabilities {
	return forge.Capabilities{Events: false, ConditionalRequests: true, MaxBatch: maxBatch, MaxChecksBatch: maxChecksBatch}
}

// tokenCache memoizes the token; both transports share one so a 401 refresh
// reaches them together.
type tokenCache struct {
	fetch func(context.Context) (string, error)

	mu     sync.Mutex
	cached string
}

func (c *tokenCache) get(ctx context.Context, refresh bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached == "" || refresh {
		tok, err := c.fetch(ctx)
		if err != nil {
			return "", err
		}
		c.cached = tok
	}
	return c.cached, nil
}

// authTransport adds the bearer token and re-reads it once on a 401.
type authTransport struct {
	base   http.RoundTripper
	tokens *tokenCache
}

func (t *authTransport) get(ctx context.Context, refresh bool) (string, error) {
	return t.tokens.get(ctx, refresh)
}

func (t *authTransport) send(req *http.Request, token string) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(r)
}

func (t *authTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	token, err := t.get(req.Context(), false)
	if err != nil {
		return nil, err
	}
	resp, err := t.send(req, token)
	if err != nil || resp.StatusCode != http.StatusUnauthorized || (req.Body != nil && req.GetBody == nil) {
		return resp, err
	}
	token, err = t.get(req.Context(), true)
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	_ = resp.Body.Close()
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		if retry.Body, err = req.GetBody(); err != nil {
			return nil, err
		}
	}
	return t.send(retry, token)
}

type gqlError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	Path    []any  `json:"path"`
}

type gqlResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []gqlError      `json:"errors"`
}

// post sends one GraphQL request and returns the decoded envelope.
func (p *Provider) post(ctx context.Context, query string, vars map[string]any) (gqlResponse, error) {
	var out gqlResponse
	reqBody, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.graphqlURL, bytes.NewReader(reqBody))
	if err != nil {
		return out, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return out, err
	}
	if b, ok := parseBudget(resp.Header, time.Now()); ok {
		p.budgetMu.Lock()
		p.budget, p.hasBudget = b, true
		p.budgetMu.Unlock()
	}
	if resp.StatusCode != http.StatusOK {
		if rl := rateLimitError(resp, body); rl != nil {
			return out, rl
		}
		return out, fmt.Errorf("graphql: %s: %s", resp.Status, truncate(body))
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, fmt.Errorf("graphql: parse response: %w", err)
	}
	// GraphQL reports an exhausted budget on a 200.
	if resp.Header.Get("X-RateLimit-Remaining") == "0" || slices.ContainsFunc(out.Errors, func(e gqlError) bool { return e.Type == "RATE_LIMITED" }) {
		// Classify from the error messages only: data on a 200 carries user text.
		msgs := make([]string, len(out.Errors))
		for i, e := range out.Errors {
			msgs[i] = e.Message
		}
		errText := []byte(strings.Join(msgs, "\n"))
		if rl := headerRateLimit(resp.Header, errText); rl != nil {
			return gqlResponse{}, rl
		}
		return gqlResponse{}, newRateLimitError(resp.Header, errText, time.Now().Add(defaultRetryAfter))
	}
	return out, nil
}

// rateLimitError classifies a non-200 response. GitHub signals secondary
// limits with a 403 or 429 and a message, often without any rate-limit header.
func rateLimitError(resp *http.Response, body []byte) *forge.RateLimitError {
	limited := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden &&
			(resp.Header.Get("X-RateLimit-Remaining") == "0" || secondaryLimit(body) || hasRetryAfter(resp.Header))
	if !limited {
		return nil
	}
	if rl := headerRateLimit(resp.Header, body); rl != nil {
		return rl
	}
	return newRateLimitError(resp.Header, body, time.Now().Add(defaultRetryAfter))
}

// Budget returns the rate-limit budget from the latest response that carried
// rate-limit headers.
func (p *Provider) Budget() (forge.Budget, bool) {
	p.budgetMu.Lock()
	defer p.budgetMu.Unlock()
	return p.budget, p.hasBudget
}

// RESTBudget returns the REST rate-limit budget from the latest REST response
// that carried rate-limit headers.
func (p *Provider) RESTBudget() (forge.Budget, bool) {
	p.budgetMu.Lock()
	defer p.budgetMu.Unlock()
	return p.restBudget, p.hasRESTBudget
}

func (p *Provider) noteRESTBudget(h http.Header) {
	b, ok := parseBudget(h, time.Now())
	if !ok {
		return
	}
	p.budgetMu.Lock()
	defer p.budgetMu.Unlock()
	p.restBudget, p.hasRESTBudget = b, true
}

func parseBudget(h http.Header, now time.Time) (forge.Budget, bool) {
	remaining, err := strconv.Atoi(h.Get("X-RateLimit-Remaining"))
	if err != nil {
		return forge.Budget{}, false
	}
	limit, _ := strconv.Atoi(h.Get("X-RateLimit-Limit"))
	used, _ := strconv.Atoi(h.Get("X-RateLimit-Used"))
	var resetAt time.Time
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		resetAt = time.Unix(reset, 0)
	}
	return forge.Budget{
		Resource:   h.Get("X-RateLimit-Resource"),
		Limit:      limit,
		Remaining:  remaining,
		Used:       used,
		Reset:      resetAt,
		ObservedAt: now,
	}, true
}

func newRateLimitError(h http.Header, body []byte, retryAfter time.Time) *forge.RateLimitError {
	return &forge.RateLimitError{RetryAfter: retryAfter, Kind: limitKind(h, body), Resource: h.Get("X-RateLimit-Resource")}
}

// limitKind: GitHub's primary limit always answers with X-RateLimit-Remaining: 0,
// so a limit response with headroom or without rate-limit headers is secondary.
func limitKind(h http.Header, body []byte) forge.RateLimitKind {
	if secondaryLimit(body) || hasRetryAfter(h) || h.Get("X-RateLimit-Remaining") != "0" {
		return forge.RateLimitSecondary
	}
	return forge.RateLimitPrimary
}

func secondaryLimit(body []byte) bool {
	msg := strings.ToLower(string(body))
	return strings.Contains(msg, "secondary rate limit") || strings.Contains(msg, "abuse")
}

func hasRetryAfter(h http.Header) bool {
	_, err := strconv.Atoi(h.Get("Retry-After"))
	return err == nil
}

func headerRateLimit(h http.Header, body []byte) *forge.RateLimitError {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil {
		return newRateLimitError(h, body, time.Now().Add(time.Duration(s)*time.Second))
	}
	if h.Get("X-RateLimit-Remaining") != "0" {
		return nil
	}
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil {
		return newRateLimitError(h, body, time.Unix(reset, 0))
	}
	return nil
}

func truncate(b []byte) string {
	if len(b) > maxErrBody {
		b = b[:maxErrBody]
	}
	return string(bytes.TrimSpace(b))
}

// firstError turns the first GraphQL error into an error, wrapping NOT_FOUND.
func firstError(errs []gqlError) error {
	if len(errs) == 0 {
		return nil
	}
	if errs[0].Type == "NOT_FOUND" {
		return fmt.Errorf("%w: %s", forge.ErrNotFound, errs[0].Message)
	}
	return fmt.Errorf("graphql: %s", errs[0].Message)
}

func (p *Provider) Get(ctx context.Context, r forge.RepoRef, number int) (forge.Change, error) {
	ref := forge.ChangeRef{Repo: r, Number: number}
	got, err := p.GetMany(ctx, []forge.ChangeRef{ref}, forge.FetchOptions{Checks: true})
	if err != nil {
		return forge.Change{}, err
	}
	f := got[ref]
	return f.Change, f.Err
}
