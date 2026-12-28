// Package coolify is a strictly read-only client for Coolify v4's
// REST API. Imported by both `kuso migrate coolify` (in cli/) and
// the /api/import/coolify/preview endpoint (in server-go/) so the
// classifier verdicts and kuso-shape mapping they emit can't drift.
//
// The client has a HARDCODED method allow-list (GET only) so a
// future bug or feature can't accidentally call DELETE / PATCH /
// POST against the source Coolify — every write happens on kuso,
// not on the user's source-of-truth instance.
package coolify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// ErrTokenRefused is a 401 or 403 from Coolify: the token is wrong, or not
// allowed to read.
var ErrTokenRefused = errors.New("coolify refused the token")

// Client wraps a base URL + bearer token. Construct with New + use
// Get to fetch a typed resource.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New constructs a Client with the default http.Transport. baseURL is
// e.g. "https://coolify.example.com" (no trailing slash, no /api/v1 path
// — we add that). Token is the "Bearer …" value.
//
// Server-side callers should prefer NewWithTransport and pass an
// SSRF-safe transport — admin users posting a baseURL pointing at
// http://10.96.0.1 (kube apiserver) or http://169.254.169.254
// (cloud metadata) would otherwise pivot the kuso server's network
// position. CLI callers go through New() because the CLI runs on
// the user's own machine; SSRF there isn't a server-side concern.
func New(baseURL, token string) *Client {
	return NewWithTransport(baseURL, token, nil)
}

// NewWithTransport is the SSRF-aware constructor. Pass an
// http.Transport whose DialContext refuses RFC1918 / link-local
// targets (see internal/httpx in server-go); nil falls back to the
// default Transport.
func NewWithTransport(baseURL, token string, t http.RoundTripper) *Client {
	c := &http.Client{Timeout: 30 * time.Second}
	if t != nil {
		c.Transport = t
	}
	return NewWithHTTPClient(baseURL, token, c)
}

// NewWithHTTPClient hands in a fully-built client. Server-side callers
// use it to attach redirect policy (CheckRedirect re-validating each
// hop) on top of the SSRF-safe transport — NewWithTransport can only
// pin the dialer, so a redirect-policy-bearing client must come in
// whole. The caller owns the timeout.
func NewWithHTTPClient(baseURL, token string, c *http.Client) *Client {
	if c == nil {
		c = &http.Client{Timeout: 30 * time.Second}
	}
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    c,
	}
}

// guard refuses anything but GET. Defence-in-depth: every callsite
// goes through Get/getRaw which already only build GET requests, but
// this lives at the http.Request layer so a future copy-paste can't
// silently introduce a write call. The user-supplied token has full
// read+write scope; we don't want our tooling to be the thing that
// accidentally tears down their production resources.
func (c *Client) guard(req *http.Request) error {
	if req.Method != http.MethodGet {
		return fmt.Errorf("coolify client refuses non-GET (%s) — this tool is read-only by design", req.Method)
	}
	return nil
}

// maxResponseBytes caps how much of a Coolify API response we'll
// read into memory. A Coolify instance (or a DNS-spoofed server)
// returning a 2 GB body would OOM the kuso-server pod via the
// /api/import/coolify/preview endpoint. 32 MiB is generous for any
// realistic inventory (thousands of apps fit comfortably).
const maxResponseBytes = 32 << 20

const (
	// maxListItems bounds a decoded list: "{}," is three bytes on the wire
	// and hundreds as a struct.
	maxListItems = 5000
	// maxDetailBytes is for the answer about one app or project, of which up
	// to detailWorkers are read at once. The totals are for all apps and all
	// projects.
	maxDetailBytes  = 1 << 20
	maxDetailTotal  = 32 << 20
	maxProjectTotal = 8 << 20
	maxEnvBytes     = 4 << 20
)

// budget is how many bytes a run of detail requests may still read.
type budget struct{ left atomic.Int64 }

func newBudget(n int64) *budget {
	b := &budget{}
	b.left.Store(n)
	return b
}

var errBudget = errors.New("the answers before it were too large together")

// getRaw fetches a path under /api/v1/. Threads ctx so the caller's
// timeout actually cancels the underlying HTTP request — the
// previous version constructed a plain http.NewRequest and the
// import handler's 60s timeout was dead code. Non-2xx is surfaced
// as an error including the status code + first 256 bytes of
// response. The body is capped at limit bytes and counted against b, if any.
func (c *Client) getRaw(ctx context.Context, path string, limit int64, b *budget) ([]byte, error) {
	if b != nil && b.left.Load() <= 0 {
		return nil, fmt.Errorf("coolify GET %s: %w", path, errBudget)
	}
	url := c.baseURL + "/api/v1" + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	if err := c.guard(req); err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("coolify GET %s: %w", path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if b != nil {
		b.left.Add(-int64(len(body)))
	}
	if err != nil {
		return nil, fmt.Errorf("coolify GET %s: read body: %w", path, err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("coolify GET %s: response exceeds %d bytes — refusing to buffer", path, limit)
	}
	if resp.StatusCode/100 != 2 {
		head := body
		if len(head) > 256 {
			head = head[:256]
		}
		err := fmt.Errorf("coolify GET %s: %d %s — %s", path, resp.StatusCode, resp.Status, strings.TrimSpace(string(head)))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return nil, fmt.Errorf("%w: %w", ErrTokenRefused, err)
		}
		return nil, err
	}
	return body, nil
}

// get is the typed variant — decodes into the supplied destination.
func get[T any](ctx context.Context, c *Client, path string, limit int64, b *budget) (T, error) {
	var out, zero T
	body, err := c.getRaw(ctx, path, limit, b)
	if err != nil {
		return zero, err
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return zero, fmt.Errorf("decode %s: %w", path, err)
	}
	return out, nil
}

// list fetches a JSON array of at most maxListItems.
func list[T any](ctx context.Context, c *Client, path string, limit int64, b *budget) ([]T, error) {
	out, err := get[capped[T]](ctx, c, path, limit, b)
	return out, err
}

// capped is a list that stops decoding at maxListItems.
type capped[T any] []T

func (l *capped[T]) UnmarshalJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	switch t, err := dec.Token(); {
	case err != nil:
		return err
	case t == nil:
		return nil
	case t != json.Delim('['):
		return fmt.Errorf("got %v, want a list", t)
	}
	for dec.More() {
		if len(*l) == maxListItems {
			return fmt.Errorf("more than %d entries", maxListItems)
		}
		var v T
		if err := dec.Decode(&v); err != nil {
			return err
		}
		*l = append(*l, v)
	}
	return nil
}
