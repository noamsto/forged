package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/noamsto/forged/forge"
)

// SubscribeOptions selects the events to receive. Number 0 watches the whole repo, empty
// Types every type, and a non-nil Since replays buffered events after that seq first.
type SubscribeOptions struct {
	Repo   forge.RepoRef
	Number int
	Types  []forge.EventType
	Since  *uint64
	// Ref watches a ref's checks and runs; RunID a single run. At most one of
	// Number, Ref and RunID is set.
	Ref   string
	RunID int64
}

// Subscribe streams the typed change events matching o until ctx is cancelled or the
// daemon closes the stream. The daemon keeps the watched keys leased while the stream is open.
func (c *Client) Subscribe(ctx context.Context, o SubscribeOptions) (<-chan forge.ChangeEvent, error) {
	q := url.Values{"repo": {o.Repo.String()}}
	if o.Number != 0 {
		q.Set("number", strconv.Itoa(o.Number))
	}
	if len(o.Types) > 0 {
		names := make([]string, len(o.Types))
		for i, t := range o.Types {
			names[i] = string(t)
		}
		q.Set("types", strings.Join(names, ","))
	}
	if o.Since != nil {
		q.Set("since", strconv.FormatUint(*o.Since, 10))
	}
	if o.Ref != "" {
		q.Set("ref", o.Ref)
	}
	if o.RunID != 0 {
		q.Set("run", strconv.FormatInt(o.RunID, 10))
	}
	resp, err := c.sendResp(ctx, http.MethodGet, "/v1/watch", q, nil)
	if err != nil {
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusBadRequest &&
			strings.HasPrefix(apiErr.Message, "unknown event type") && usesNewTarget(o) {
			return nil, ErrStaleDaemon
		}
		return nil, err
	}
	// A daemon that predates ref/run targets ignores those parameters and would stream the
	// whole repo's PR events.
	if (o.Ref != "" || o.RunID != 0) && resp.Header.Get("X-Forged-Target") == "" {
		_ = resp.Body.Close()
		return nil, ErrStaleDaemon
	}
	ch := make(chan forge.ChangeEvent)
	go stream(ctx, resp.Body, ch)
	return ch, nil
}

// usesNewTarget reports whether o relies on a ref or run target or a ref/run event type, which
// a daemon that predates them rejects as an unknown event type.
func usesNewTarget(o SubscribeOptions) bool {
	if o.Ref != "" || o.RunID != 0 {
		return true
	}
	return slices.ContainsFunc(o.Types, func(t forge.EventType) bool {
		return strings.HasPrefix(string(t), "run.") || strings.HasPrefix(string(t), "ref_checks.")
	})
}

// stream decodes newline-delimited events from body into ch, closing both when it ends.
func stream(ctx context.Context, body io.ReadCloser, ch chan<- forge.ChangeEvent) {
	defer close(ch)
	defer func() { _ = body.Close() }()
	sc := bufio.NewScanner(body)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var ev forge.ChangeEvent
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			return
		}
		select {
		case ch <- ev:
		case <-ctx.Done():
			return
		}
	}
}
