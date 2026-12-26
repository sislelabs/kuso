// Package kusoApi is the HTTP client the kuso CLI uses to talk to a
// kuso server. Thin wrapper over resty: every endpoint is a one-line
// method that returns the raw *resty.Response so callers can decide
// how to decode (most use json.Unmarshal on resp.Body()).
//
// All requests carry a bearer token set by SetApiUrl. The token comes
// from ~/.kuso/credentials.yaml after `kuso login`.
package kusoApi

import (
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-resty/resty/v2"
)

//go:embed VERSION
var embeddedVersion string

// KusoClient wraps the resty client the CLI reuses across calls so every
// method is just `client.Method(path)`.
type KusoClient struct {
	baseURL string
	client  *request

	skipImageCheck bool

	// OnResponse, when set, sees every answered request. Only -o json uses
	// it, to report what the API returned.
	OnResponse func(method string, status int, body []byte)

	// ExtraQuery, when set, adds query parameters to every request of a
	// method: --propose and --now.
	ExtraQuery func(method string) map[string]string
	// OnDeferred, when set, sees an answer that took the change but did
	// not make it yet: a change request for an admin, or a delete into
	// the recycle bin.
	OnDeferred func(body []byte)

	// ServerVersion is the X-Kuso-Server-Version the last answer carried.
	ServerVersion string

	// Warnings receives the database-outage warning; nil means os.Stderr.
	Warnings io.Writer
	dbDown   atomic.Bool
}

// dbStateHeader is set on every /api answer while kuso-server can't reach
// its Postgres; reads served from the cluster still answer 200.
const dbStateHeader = "X-Kuso-Db"

// DBUnavailableWarning is printed once per outage, on stderr.
const DBUnavailableWarning = "warning: kuso's database is unavailable: lists may be empty or stale"

// DBUnavailable reports whether the last answer said kuso's database is
// down. An empty list is then no proof that nothing exists.
func (k *KusoClient) DBUnavailable() bool { return k != nil && k.dbDown.Load() }

func (k *KusoClient) noteDBState(h http.Header) {
	down := h.Get(dbStateHeader) == "unavailable"
	if k.dbDown.Swap(down) || !down {
		return
	}
	w := k.Warnings
	if w == nil {
		w = os.Stderr
	}
	fmt.Fprintln(w, DBUnavailableWarning)
}

// deferred reports an answer that recorded a change request or moved
// something to the recycle bin.
func deferred(status int, body []byte) bool {
	if status != 200 && status != 202 {
		return false
	}
	var v struct {
		ChangeRequest *struct{} `json:"changeRequest"`
		InBin         bool      `json:"inBin"`
	}
	if json.Unmarshal(body, &v) != nil {
		return false
	}
	return status == 202 && v.ChangeRequest != nil || v.InBin
}

// request keeps the `k.client.SetBody(x); k.client.Post(p)` call shape
// while building a fresh *resty.Request per HTTP call. A single shared
// resty.Request kept the last SetBody/SetHeader and re-sent it on the
// next body-less POST/PUT/DELETE in the same process.
type request struct {
	rc, dl          *resty.Client
	token, host, ua string
	// session is sent as X-Kuso-Session (KUSO_SESSION), so the server
	// records an agent's changes under its session.
	session string
	// Body / headers are pending state for the next verb call only.
	Body    any
	headers map[string]string
}

func (r *request) base() *resty.Request {
	req := r.rc.R().
		SetAuthScheme("Bearer").
		SetAuthToken(r.token).
		SetHeader("Host", r.host).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("User-Agent", r.ua)
	if r.session != "" {
		req.SetHeader(SessionHeader, r.session)
	}
	return req
}

// SessionHeader names the agent session a request belongs to.
const SessionHeader = "X-Kuso-Session"

func (r *request) SetBody(body any) *request {
	r.Body = body
	return r
}

func (r *request) SetHeader(key, value string) *request {
	if r.headers == nil {
		r.headers = map[string]string{}
	}
	r.headers[key] = value
	return r
}

// take returns a fresh request carrying the pending body/headers and
// clears them so they apply to exactly one call.
func (r *request) take() *resty.Request {
	req := r.base()
	if r.Body != nil {
		req.SetBody(r.Body)
	}
	for k, v := range r.headers {
		req.SetHeader(k, v)
	}
	r.Body, r.headers = nil, nil
	return req
}

func (r *request) Get(url string) (*resty.Response, error) { return r.take().Get(url) }
func (r *request) GetCtx(ctx context.Context, url string) (*resty.Response, error) {
	return r.take().SetContext(ctx).Get(url)
}
func (r *request) Post(url string) (*resty.Response, error)   { return r.take().Post(url) }
func (r *request) Put(url string) (*resty.Response, error)    { return r.take().Put(url) }
func (r *request) Patch(url string) (*resty.Response, error)  { return r.take().Patch(url) }
func (r *request) Delete(url string) (*resty.Response, error) { return r.take().Delete(url) }

// Sentinel errors callers check via errors.Is.
var (
	ErrNotConfigured   = errors.New("kuso is not configured — run `kuso login --api <instance-url>` first")
	ErrUnauthenticated = errors.New("not authenticated: run `kuso login`")
)

// Init wires up the client with a base URL + bearer token and returns
// a fresh pre-authenticated resty.Request so legacy callers can chain on it.
// Most code should pass through one of the typed methods (GetProjects,
// CreateBuild, …) instead of touching the request directly.
func (k *KusoClient) Init(baseURL, bearerToken string) *resty.Request {
	k.SetApiUrl(baseURL, bearerToken)
	return k.client.base()
}

// SetApiUrl reconfigures the client for a new instance. Called by
// `kuso login` and `kuso remote select` so the user can flip between
// kuso instances without restarting.
//
// Special case: localhost URLs route to localhost:<port> with a
// "kuso.localhost" Host header. Lets developers run a local server on
// a vhost name without reaching for /etc/hosts edits.
func (k *KusoClient) SetApiUrl(apiURL, bearerToken string) {
	host := apiURL
	parsed, err := url.Parse(apiURL)
	if err != nil {
		// Fall back to the raw input — the user's next request will
		// fail with a clearer error than parse-stage panic.
		k.baseURL = apiURL
	} else if h := strings.ToLower(parsed.Hostname()); h == "localhost" || strings.HasSuffix(h, ".localhost") {
		k.baseURL = parsed.Scheme + "://localhost"
		if parsed.Port() != "" {
			k.baseURL += ":" + parsed.Port()
		}
		host = "kuso.localhost"
	} else {
		k.baseURL = apiURL
		host = parsed.Host
	}

	ua := "kuso-cli/" + strings.TrimSpace(embeddedVersion)
	// Per-request timeout. Long enough to absorb a slow build-poller
	// tick on a busy cluster; short enough that a wedged server
	// doesn't hang `kuso ...` indefinitely. The previous (no-timeout)
	// default meant CI runs would block forever on a stalled API.
	// Override with KUSO_CLI_TIMEOUT=<go-duration> (e.g. "30s", "5m").
	timeout := 60 * time.Second
	if v := strings.TrimSpace(os.Getenv("KUSO_CLI_TIMEOUT")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			timeout = d
		}
	}
	rc := k.newResty(timeout)
	// Downloads (backup dumps) can legitimately run far past the
	// per-request timeout, so they get their own client without one.
	k.client = &request{rc: rc, dl: k.newResty(0), token: bearerToken, host: host, ua: ua, session: SessionFromEnv(os.Getenv, cwdOrEmpty())}
}

func cwdOrEmpty() string {
	d, _ := os.Getwd()
	return d
}

// ErrNotKuso marks an answer that didn't come from kuso's API, so a write it
// answers was not made.
var ErrNotKuso = errors.New("not an answer from kuso's API")

// checkRedirect follows redirects of a read, and of a write only when the
// method and body go along to the same host. Go turns a redirected POST or
// DELETE into a GET, whose 200 would read as success.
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
	return fmt.Errorf("%w: nothing was changed, because %s redirects to %s and a %s can't follow that; if that is the instance's address, log in with it: kuso login --api %s",
		ErrNotKuso, first.URL.Scheme+"://"+first.URL.Host, req.URL.Scheme+"://"+req.URL.Host, first.Method, req.URL.Scheme+"://"+req.URL.Host)
}

// checkAnswer refuses a success that didn't come from kuso: a login wall or a
// proxy in front of it. An addon's web UI is the one real page.
func checkAnswer(r *resty.Response) error {
	u := r.Request.RawRequest.URL
	if r.StatusCode() >= 300 || strings.Contains(u.Path, "/webui") {
		return nil
	}
	if strings.HasPrefix(r.Header().Get("Content-Type"), "text/html") {
		return fmt.Errorf("%w: %s answered with a web page (a login page or proxy in front of it, or the wrong address)", ErrNotKuso, u.Host)
	}
	if foreignWrite(r) {
		return fmt.Errorf("%w: %s answered the %s with something that is not from kuso (a proxy in front of it, or the wrong address), so don't count on the change", ErrNotKuso, u.Host, r.Request.Method)
	}
	return nil
}

// foreignWrite reports a write answered by something other than kuso. Since
// v0.9.54 every answer of kuso's carries its version; an older server's is
// JSON, a typed file, or empty with 201, 202 or 204.
func foreignWrite(r *resty.Response) bool {
	switch r.Request.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return false
	}
	if r.Header().Get("X-Kuso-Server-Version") != "" {
		return false
	}
	if len(r.Body()) == 0 {
		return r.StatusCode() == http.StatusOK
	}
	media, _, _ := strings.Cut(r.Header().Get("Content-Type"), ";")
	media = strings.ToLower(strings.TrimSpace(media))
	return (media == "" || media == "text/plain") && !json.Valid(r.Body())
}

// newResty builds a resty client for the configured instance; timeout 0
// means no overall request timeout.
func (k *KusoClient) newResty(timeout time.Duration) *resty.Client {
	rc := resty.New().SetBaseURL(k.baseURL)
	if timeout > 0 {
		rc.SetTimeout(timeout)
	}
	// Central not-configured gate. Execute() always constructs the
	// client — even with no saved instance — so a fresh install used to
	// surface resty's raw `Get "/api/projects": unsupported protocol
	// scheme ""` on every command. Every one of the ~216 typed methods
	// funnels through this resty client, so one request middleware
	// covers them all: empty base URL → ErrNotConfigured (resty unwraps
	// its internal retry wrapper before returning, so errors.Is still
	// matches the sentinel).
	rc.OnBeforeRequest(func(_ *resty.Client, r *resty.Request) error {
		if strings.TrimSpace(k.baseURL) == "" {
			return ErrNotConfigured
		}
		if k.ExtraQuery != nil {
			for key, v := range k.ExtraQuery(r.Method) {
				r.SetQueryParam(key, v)
			}
		}
		return nil
	})
	rc.SetRedirectPolicy(resty.RedirectPolicyFunc(checkRedirect))
	rc.OnAfterResponse(func(_ *resty.Client, r *resty.Response) error {
		if err := checkAnswer(r); err != nil {
			return err
		}
		if v := r.Header().Get("X-Kuso-Server-Version"); v != "" {
			k.ServerVersion = v
		}
		k.noteDBState(r.Header())
		if k.OnResponse != nil {
			k.OnResponse(r.Request.Method, r.StatusCode(), r.Body())
		}
		if k.OnDeferred != nil && deferred(r.StatusCode(), r.Body()) {
			k.OnDeferred(r.Body())
		}
		return nil
	})
	// Fresh installs default to LE *staging* certs — the browser warns
	// and Go's http.Client outright rejects. We honor KUSO_INSECURE=1
	// so the same `kuso login …` shown in the install footer actually
	// works against a brand-new box, without requiring the user to
	// figure out cert plumbing on day one. Off by default; once the
	// instance is flipped to LE prod, unset it.
	if v := strings.TrimSpace(os.Getenv("KUSO_INSECURE")); v == "1" || strings.EqualFold(v, "true") {
		rc = rc.SetTLSClientConfig(&tls.Config{InsecureSkipVerify: true})
	}
	return rc
}

// BaseURL returns the configured kuso API root. The logs --follow
// path needs this to derive a ws:// URL from the same instance config
// the rest of the CLI is using.
func (k *KusoClient) BaseURL() string { return k.baseURL }

// HostHeader is the Host header REST calls send (differs from BaseURL's
// host under the localhost dev rewrite).
func (k *KusoClient) HostHeader() string { return k.conn().host }

// BearerToken exposes the JWT so the WebSocket dialer can pass it as
// a Sec-WebSocket-Protocol value (browsers can't set Authorization on
// WS upgrades; we follow the same convention).
func (k *KusoClient) BearerToken() string { return k.conn().token }

// conn is the configured connection, empty before Init.
func (k *KusoClient) conn() request {
	if k.client == nil {
		return request{}
	}
	return *k.client
}

// ensureReady returns an error if the client wasn't initialized via
// Init/SetApiUrl. Used by methods that perform real I/O.
func (k *KusoClient) ensureReady() error {
	if k == nil || k.client == nil || k.baseURL == "" {
		return ErrNotConfigured
	}
	return nil
}

// ---------- Auth ----------

// Login posts username/password to /api/auth/login. The response body
// carries the access_token the CLI persists into credentials.yaml. code is
// a two-factor or recovery code, empty for accounts without one.
func (k *KusoClient) Login(username, password, code string) (*resty.Response, error) {
	if err := k.ensureReady(); err != nil {
		return nil, err
	}
	body := map[string]string{"username": username, "password": password}
	if code != "" {
		body["code"] = code
	}
	k.client.SetBody(body)
	return k.client.Post("/api/auth/login")
}

// ---------- Generic ----------

// Download GETs path without the per-request timeout and leaves the body
// unread: the caller streams resp.RawBody() and must close it. For
// multi-GB backup dumps that must not be buffered in memory.
func (k *KusoClient) Download(path string) (*resty.Response, error) {
	if err := k.ensureReady(); err != nil {
		return nil, err
	}
	req := k.client.dl.R().
		SetDoNotParseResponse(true).
		SetAuthScheme("Bearer").
		SetAuthToken(k.client.token).
		SetHeader("Host", k.client.host).
		SetHeader("Accept", "application/json").
		SetHeader("User-Agent", k.client.ua)
	resp, err := req.Get(path)
	if err != nil {
		return resp, err
	}
	// resty skips the response checks for a body it leaves unread.
	if err := checkAnswer(resp); err != nil {
		_ = resp.RawBody().Close()
		return nil, err
	}
	return resp, nil
}

// postSlow POSTs a call the server itself may take minutes over, with room
// for its answer instead of the per-request timeout.
func (k *KusoClient) postSlow(path string, body any, timeout time.Duration) (*resty.Response, error) {
	if err := k.ensureReady(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r := k.client.dl.R()
	if k.client.session != "" {
		r.SetHeader(SessionHeader, k.client.session)
	}
	return r.SetContext(ctx).
		SetAuthScheme("Bearer").
		SetAuthToken(k.client.token).
		SetHeader("Host", k.client.host).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("User-Agent", k.client.ua).
		SetBody(body).
		Post(path)
}

// RawGet hits an arbitrary path under the configured base URL. Used
// by the few endpoints that don't have a typed wrapper yet (system
// version checks, etc.). Path must start with "/".
func (k *KusoClient) RawGet(path string) (*resty.Response, error) {
	if err := k.ensureReady(); err != nil {
		return nil, err
	}
	return k.client.Get(path)
}
