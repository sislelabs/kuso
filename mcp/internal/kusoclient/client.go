// Package kusoclient is a thin HTTP client for the kuso server REST API.
//
// It is intentionally minimal: the MCP layer above it does the shaping into
// intent-grouped tools, so this client just authenticates, parses JSON,
// and returns Go types.
package kusoclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sislelabs/kuso/mcp/internal/config"
)

// Client wraps an http.Client and the kuso server URL + token.
type Client struct {
	cfg  *config.Config
	http *http.Client

	mu    sync.Mutex
	token string
}

// requestTimeout sits above the server's 30s apply budget, so a slow
// apply isn't cancelled mid-way by the client hanging up.
const requestTimeout = 60 * time.Second

// maxResponseBytes bounds what one API answer may take in memory; every
// tool trims far below it.
const maxResponseBytes = 16 << 20

// New returns a Client backed by an http.Client with a sensible timeout.
func New(cfg *config.Config) *Client {
	return &Client{
		cfg: cfg,
		http: &http.Client{
			Timeout:       requestTimeout,
			Transport:     withSession(cfg.Transport, cfg.Session),
			CheckRedirect: checkRedirect,
		},
		token: cfg.Token,
	}
}

func (c *Client) bearer() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// send does req with the current token. On a 401 it re-reads the token
// (cfg.Refresh) and, if that gives a different one, retries once with it:
// another process renewed the token this one was started with.
func (c *Client) send(req *http.Request) (*http.Response, error) {
	return c.sendVia(c.http, req)
}

func (c *Client) sendVia(hc *http.Client, req *http.Request) (*http.Response, error) {
	sent := c.bearer()
	req.Header.Set("Authorization", "Bearer "+sent)
	resp, err := hc.Do(req)
	if err == nil {
		noteDBState(req.Context(), resp.Header)
	}
	if err != nil || resp.StatusCode != http.StatusUnauthorized || c.cfg.Refresh == nil {
		return checkAnswer(resp, err)
	}
	next := c.cfg.Refresh()
	if next == "" || next == sent || (req.Body != nil && req.Body != http.NoBody && req.GetBody == nil) {
		return resp, nil
	}
	c.mu.Lock()
	if c.token == sent {
		c.token = next
	}
	c.mu.Unlock()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	// net/http resends the body through req.GetBody.
	retry := req.Clone(req.Context())
	retry.Header.Set("Authorization", "Bearer "+next)
	resp, err = hc.Do(retry)
	if err == nil {
		noteDBState(req.Context(), resp.Header)
	}
	return checkAnswer(resp, err)
}

// ErrNotKuso marks an answer that didn't come from kuso's API, so a write it
// answers was not made.
var ErrNotKuso = errors.New("not an answer from kuso's API")

// checkRedirect mirrors the CLI's (cli/pkg/kusoApi): it follows redirects of
// a read, and of a write only when the method and body go along to the same
// host. Go turns a redirected POST or DELETE into a GET, whose 200 would read
// as success.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0]
	if first.Method == http.MethodGet || first.Method == http.MethodHead {
		return nil
	}
	if req.Method == first.Method && strings.EqualFold(req.URL.Hostname(), first.URL.Hostname()) {
		return nil
	}
	to := req.URL.Scheme + "://" + req.URL.Host
	return fmt.Errorf("%w: nothing was changed, because %s redirects to %s and a %s can't follow that; if that is the instance's address, set KUSO_URL to it",
		ErrNotKuso, first.URL.Scheme+"://"+first.URL.Host, to, first.Method)
}

// checkAnswer refuses a web page that came back as a success: a login wall
// or a proxy in front of kuso.
func checkAnswer(resp *http.Response, err error) (*http.Response, error) {
	if err != nil || resp.StatusCode >= 300 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return resp, err
	}
	_ = resp.Body.Close()
	return nil, fmt.Errorf("%w: %s answered with a web page (a login page or proxy in front of it, or the wrong address)", ErrNotKuso, resp.Request.URL.Host)
}

// sessionHeader names the agent session a request belongs to.
const sessionHeader = "X-Kuso-Session"

// withSession sends session on every request rt carries.
func withSession(rt http.RoundTripper, session string) http.RoundTripper {
	if session == "" {
		return rt
	}
	if rt == nil {
		rt = http.DefaultTransport
	}
	return sessionTransport{rt: rt, session: session}
}

type sessionTransport struct {
	rt      http.RoundTripper
	session string
}

func (t sessionTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set(sessionHeader, t.session)
	return t.rt.RoundTrip(req)
}

// URL returns the base URL of the configured kuso server.
func (c *Client) URL() string { return c.cfg.URL }

// Reauth says how to get a token the server accepts, for a 401; "" when
// the server's own answer says it.
func (c *Client) Reauth() string { return c.cfg.Reauth }

// ReadOnly reports whether mutating endpoints should be refused.
func (c *Client) ReadOnly() bool { return c.cfg.ReadOnly }

// DeployOnly reports whether the token may only deploy and read.
func (c *Client) DeployOnly() bool { return c.cfg.DeployOnly }

// ReadOnlyError refuses what, saying why this server only reads: the
// --read-only flag, or (on the kuso server's /mcp) the token's scope.
func (c *Client) ReadOnlyError(what string) error {
	why := c.cfg.ReadOnlyReason
	if why == "" {
		why = "kuso-mcp is running in --read-only mode"
	}
	return fmt.Errorf("%w: %s; %s is refused", ErrReadOnly, why, what)
}

// APIError is returned when the kuso server replies with a non-2xx status.
type APIError struct {
	Status int
	Path   string
	Body   string
	// Hint follows the server's message: how to get a token it accepts.
	Hint string
}

// APIError is the error for a non-2xx answer to path.
func (c *Client) APIError(status int, path string, body []byte) *APIError {
	e := &APIError{Status: status, Path: path, Body: string(body)}
	if status == http.StatusUnauthorized {
		e.Hint = c.cfg.Reauth
	}
	return e
}

// Busy reports whether err is the server asking for a retry: over capacity,
// rate limited or restarting.
func Busy(err error) bool {
	var e *APIError
	if !errors.As(err, &e) {
		return false
	}
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// errBodyLimit caps how much of a server error body is surfaced in an
// error string. Validation errors can run long (multi-field kuso.yaml
// diagnostics), and the actionable part is often past the first couple
// hundred characters — so keep this generous. The full body is always
// available on APIError.Body.
const errBodyLimit = 2000

func (e *APIError) Error() string {
	env := e.Envelope()
	msg := env.Error
	if msg == "" {
		msg = e.Body
	}
	out := fmt.Sprintf("kuso server %s returned %d %s: %s", e.Path, e.Status, env.Code, truncate(msg, errBodyLimit))
	if e.Hint != "" {
		out += "; " + e.Hint
	}
	return out
}

// Envelope is the server's JSON error envelope. Code falls back to the one
// the server derives from the status, so an older server or a proxy's
// answer still carries one.
type Envelope struct {
	Error     string `json:"error"`
	Code      string `json:"code"`
	RequestID string `json:"requestId"`
}

// Envelope decodes the body; the raw body always stays on APIError.Body.
func (e *APIError) Envelope() Envelope {
	var env Envelope
	if t := strings.TrimSpace(e.Body); strings.HasPrefix(t, "{") {
		_ = json.Unmarshal([]byte(t), &env)
	}
	if env.Code == "" {
		env.Code = statusCode(e.Status)
	}
	return env
}

// statusCode mirrors server-go/internal/httperr.Code, except that a 502 or
// 504 without a code is the ingress answering for a restarting server, so
// it is unavailable (retry) rather than internal.
func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGone:
		return "gone"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnprocessableEntity:
		return "invalid"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return "unavailable"
	}
	if status >= 500 {
		return "internal"
	}
	return "error"
}

// ErrReadOnly marks a refusal by --read-only or the token's scope.
var ErrReadOnly = errors.New("read-only")

// ErrUnreachable marks a request that never got an answer from kuso.
var ErrUnreachable = errors.New("kuso server request failed")

// GetJSON issues a GET against the kuso server and decodes the JSON response
// into out. If out is nil, the response body is discarded. Path must begin
// with a slash (e.g. "/api/apps").
func (c *Client) GetJSON(ctx context.Context, path string, out any) error {
	return c.doJSON(ctx, http.MethodGet, path, nil, out)
}

// GetJSONHeader is GetJSON that also returns the response headers, which
// carry the paging cursors of large lists.
func (c *Client) GetJSONHeader(ctx context.Context, path string, out any) (http.Header, error) {
	return c.do(ctx, http.MethodGet, path, nil, out)
}

// PostJSON issues a POST with a JSON body and decodes the JSON response.
func (c *Client) PostJSON(ctx context.Context, path string, body, out any) error {
	if c.cfg.ReadOnly {
		return c.ReadOnlyError(http.MethodPost + " " + path)
	}
	return c.doJSON(ctx, http.MethodPost, path, body, out)
}

// PostJSONTimeout is PostJSON for a request the server may take up to
// timeout to answer, past the usual request timeout.
func (c *Client) PostJSONTimeout(ctx context.Context, path string, body, out any, timeout time.Duration) error {
	if c.cfg.ReadOnly {
		return c.ReadOnlyError(http.MethodPost + " " + path)
	}
	hc := *c.http
	hc.Timeout = max(timeout, requestTimeout)
	_, err := c.doVia(ctx, &hc, http.MethodPost, path, body, out)
	return err
}

// PostWithWarning is PostJSON without a decoded reply that returns the
// server's X-Kuso-Warning header: a write that landed, with a caveat.
func (c *Client) PostWithWarning(ctx context.Context, path string, body any) (string, error) {
	if c.cfg.ReadOnly {
		return "", c.ReadOnlyError(http.MethodPost + " " + path)
	}
	h, err := c.do(ctx, http.MethodPost, path, body, nil)
	if err != nil {
		return "", err
	}
	return h.Get("X-Kuso-Warning"), nil
}

// PostRaw issues a POST with a raw body (e.g. text/yaml) and decodes
// the JSON response. Read-only mode treats `plan` semantics as
// read-side: callers pass readOnlyOk=true when the endpoint they
// hit is non-mutating despite being a POST (e.g. /apply?dryRun=1).
// Other callers leave readOnlyOk=false and inherit the standard
// read-only refusal.
func (c *Client) PostRaw(ctx context.Context, path, contentType string, body []byte, readOnlyOk bool, out any) error {
	if c.cfg.ReadOnly && !readOnlyOk {
		return c.ReadOnlyError(http.MethodPost + " " + path)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL+path, strings.NewReader(string(body)))
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.send(req)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return c.APIError(resp.StatusCode, path, respBody)
	}
	if out == nil || len(respBody) == 0 {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("decode %s response: %w (body: %s)", path, err, truncate(string(respBody), 200))
	}
	return nil
}

// DeleteJSON issues a DELETE. Refused in read-only mode.
func (c *Client) DeleteJSON(ctx context.Context, path string) error {
	_, err := c.DeleteWithWarning(ctx, path)
	return err
}

// DeleteWithWarning is DeleteJSON that also returns the server's
// X-Kuso-Warning header: a non-fatal problem on a delete that landed.
func (c *Client) DeleteWithWarning(ctx context.Context, path string) (string, error) {
	if c.cfg.ReadOnly {
		return "", c.ReadOnlyError(http.MethodDelete + " " + path)
	}
	h, err := c.do(ctx, http.MethodDelete, path, nil, nil)
	if err != nil {
		return "", err
	}
	return h.Get("X-Kuso-Warning"), nil
}

// DeleteKept is DeleteWithWarning that also returns the reply's message:
// with the recycle bin on, until when the object can be restored.
func (c *Client) DeleteKept(ctx context.Context, path string) (message, warning string, err error) {
	if c.cfg.ReadOnly {
		return "", "", c.ReadOnlyError(http.MethodDelete + " " + path)
	}
	var out struct {
		Message string `json:"message"`
	}
	h, err := c.do(ctx, http.MethodDelete, path, nil, &out)
	if err != nil {
		return "", "", err
	}
	return out.Message, h.Get("X-Kuso-Warning"), nil
}

// PutJSON issues a PUT with a JSON body. Refused in read-only mode.
func (c *Client) PutJSON(ctx context.Context, path string, body, out any) error {
	if c.cfg.ReadOnly {
		return c.ReadOnlyError(http.MethodPut + " " + path)
	}
	return c.doJSON(ctx, http.MethodPut, path, body, out)
}

// PatchJSON issues a PATCH with a JSON body. Refused in read-only mode.
func (c *Client) PatchJSON(ctx context.Context, path string, body, out any) error {
	if c.cfg.ReadOnly {
		return c.ReadOnlyError(http.MethodPatch + " " + path)
	}
	return c.doJSON(ctx, http.MethodPatch, path, body, out)
}

// PatchWithWarning is PatchJSON without a decoded reply that returns the
// server's X-Kuso-Warning header.
func (c *Client) PatchWithWarning(ctx context.Context, path string, body any) (string, error) {
	if c.cfg.ReadOnly {
		return "", c.ReadOnlyError(http.MethodPatch + " " + path)
	}
	h, err := c.do(ctx, http.MethodPatch, path, body, nil)
	if err != nil {
		return "", err
	}
	return h.Get("X-Kuso-Warning"), nil
}

// Raw sends one request and returns the answer whatever its status, for a
// caller that reports the status itself. Refused in read-only mode unless
// the method is GET.
func (c *Client) Raw(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	if c.cfg.ReadOnly && method != http.MethodGet {
		return 0, nil, c.ReadOnlyError(method + " " + path)
	}
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.URL+proposePath(ctx, method, path), rdr)
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.send(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	recordProposal(ctx, resp.StatusCode, respBody)
	return resp.StatusCode, respBody, nil
}

func (c *Client) doJSON(ctx context.Context, method, path string, body, out any) error {
	_, err := c.do(ctx, method, path, body, out)
	return err
}

// do is doJSON returning the response headers.
func (c *Client) do(ctx context.Context, method, path string, body, out any) (http.Header, error) {
	return c.doVia(ctx, c.http, method, path, body, out)
}

func (c *Client) doVia(ctx context.Context, hc *http.Client, method, path string, body, out any) (http.Header, error) {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encode request body: %w", err)
		}
		rdr = strings.NewReader(string(buf))
	}

	req, err := http.NewRequestWithContext(ctx, method, c.cfg.URL+proposePath(ctx, method, path), rdr)
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.sendVia(hc, req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreachable, err)
	}
	defer resp.Body.Close()

	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.APIError(resp.StatusCode, path, respBody)
	}
	if recordProposal(ctx, resp.StatusCode, respBody) || out == nil || len(respBody) == 0 {
		return resp.Header, nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return nil, fmt.Errorf("decode %s response: %w (body: %s)", path, err, truncate(string(respBody), 200))
	}
	return resp.Header, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
