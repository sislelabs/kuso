package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-chi/chi/v5"
	mcpembed "github.com/sislelabs/kuso/mcp/embed"

	"kuso/server/internal/actor"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/httperr"
	"kuso/server/internal/version"
)

const (
	mcpPath = "/mcp"
	// mcpConcurrent bounds the API requests the tools of one replica run at
	// a time, so agents can't take every in-flight slot from the dashboard.
	// A call holds a slot only during such a request: a wait sleeps without.
	mcpConcurrent = 16
	// mcpQueue is how long an API request waits for one.
	mcpQueue = 10 * time.Second
	// mcpOpen bounds the calls one replica has open, waiting ones included,
	// and mcpOpenPerToken one token's.
	mcpOpen         = 512
	mcpOpenPerToken = 64
	// mcpPerMinute is the cap on one token's requests.
	mcpPerMinute = 240
	// mcpMaxAnswer bounds what one API answer may take in memory.
	mcpMaxAnswer = 16 << 20
)

// mountMCP serves the kuso-mcp tools at /mcp. A tool call becomes ordinary
// API requests with the caller's own token, run through the whole router in
// process, so authentication, scopes, limits and audit are exactly what that
// token gets over HTTP. KUSO_MCP_HTTP=off leaves the route out.
func mountMCP(r chi.Router, d Deps) {
	if d.Issuer == nil || strings.EqualFold(strings.TrimSpace(os.Getenv("KUSO_MCP_HTTP")), "off") {
		return
	}
	base := publicBaseURL()
	if base == "" {
		base = "http://kuso-server"
	}
	m := &mcpServer{api: r, db: d.DB, audit: d.Audit, logger: d.Logger, slots: make(chan struct{}, mcpConcurrent), open: map[string]int{}}
	m.tools = mcpembed.Handler(version.Version(), base, m.caller)
	r.Group(func(r chi.Router) {
		r.Use(mcpGate)
		r.Use(d.Issuer.Middleware())
		r.Post(mcpPath, m.serve)
	})
}

type mcpServer struct {
	api    http.Handler
	tools  http.Handler
	db     *db.DB
	audit  *audit.Service
	logger *slog.Logger
	slots  chan struct{}

	mu    sync.Mutex
	total int
	open  map[string]int
}

// mcpGate takes a bearer token and nothing else. A cookie never
// authenticates here, so no page in a browser can act through a session; an
// Origin from another site and a Host that isn't this instance are refused
// as well (DNS rebinding).
func mcpGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" && !sameOriginHost(o, r.Host) {
			httperr.Write(w, http.StatusForbidden, "requests from another origin are refused")
			return
		}
		if !mcpHostAllowed(r.Host) {
			httperr.Write(w, http.StatusForbidden, "this instance does not answer on that host name")
			return
		}
		if !hasBearerAuth(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="kuso"`)
			httperr.Write(w, http.StatusUnauthorized, "send a kuso API token: Authorization: Bearer <token> (kuso token create --access read)")
			return
		}
		r.Header.Del("Cookie")
		next.ServeHTTP(w, r)
	})
}

// publicBaseURL is where people reach this instance, "" when not configured.
func publicBaseURL() string {
	if u := strings.TrimRight(strings.TrimSpace(os.Getenv("KUSO_PUBLIC_URL")), "/"); u != "" {
		return u
	}
	if d := strings.TrimSpace(os.Getenv("KUSO_DOMAIN")); d != "" {
		return "https://" + d
	}
	return ""
}

// mcpHostAllowed: the public host, or a name only the cluster or the machine
// itself resolves. Without a configured public URL every host is.
func mcpHostAllowed(host string) bool {
	u, err := url.Parse(publicBaseURL())
	if err != nil || u.Hostname() == "" {
		return true
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	if host == strings.ToLower(u.Hostname()) || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	for _, name := range []string{"kuso-server", "kuso-server.kuso"} {
		for _, suffix := range []string{"", ".svc", ".svc.cluster.local"} {
			if host == name+suffix {
				return true
			}
		}
	}
	return false
}

func (m *mcpServer) serve(w http.ResponseWriter, r *http.Request) {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		httperr.Write(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	key := claims.ID
	if key == "" {
		key = claims.UserID
	}
	if !httphandlers.AllowRequest(r.Context(), w, "mcp:"+key, mcpPerMinute, time.Minute) {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		httperr.Write(w, http.StatusRequestEntityTooLarge, "request body too large")
		return
	}
	// The limits count requests, so one request is one call.
	if t := bytes.TrimSpace(body); len(t) > 0 && t[0] == '[' {
		httperr.Write(w, http.StatusBadRequest, "JSON-RPC batches are not supported; send one message per request")
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if code, msg := m.enter(key); code != 0 {
		w.Header().Set("Retry-After", "2")
		httperr.Write(w, code, msg)
		return
	}
	defer m.leave(key)
	m.tools.ServeHTTP(w, r)
}

func (m *mcpServer) enter(key string) (code int, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.open[key] >= mcpOpenPerToken:
		return http.StatusTooManyRequests, "this token has too many MCP calls open at once, retry shortly"
	case m.total >= mcpOpen:
		return http.StatusServiceUnavailable, "too many MCP calls at once, retry shortly"
	}
	m.open[key]++
	m.total++
	return 0, ""
}

func (m *mcpServer) leave(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.total--
	if m.open[key]--; m.open[key] <= 0 {
		delete(m.open, key)
	}
}

// caller limits what the tools may do to what the token says: only a scoped
// token that allows deploys or more may change anything. An unscoped token
// (a login, or full access to every project) reads: it carries its owner's
// whole authority, which nobody handed to an agent on purpose.
func (m *mcpServer) caller(r *http.Request) *mcpembed.Caller {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		return nil
	}
	why := ""
	switch {
	case claims.Scope == nil && claims.Strategy == "token":
		why = "this token has full access to every project, so /mcp only reads with it; to let an agent change things, create a token limited to the projects it may change (kuso token create --project <p>, optionally --env or --access deploy)"
	case claims.Scope == nil:
		why = "a login session only reads on /mcp; to let an agent change things, create an API token limited to the projects it may change (kuso token create --project <p>, optionally --env or --access deploy)"
	case claims.Scope.Access != auth.AccessDeploy && claims.Scope.Access != auth.AccessFull:
		why = "this API token's scope is " + string(claims.Scope.Access) + "-only"
	case r.URL.Query().Get("readonly") == "1":
		why = "the client asked for read-only (?readonly=1)"
	}
	readOnly := why != ""
	return &mcpembed.Caller{
		Token:          strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")),
		ReadOnly:       readOnly,
		ReadOnlyReason: why,
		DeployOnly:     claims.Scope != nil && claims.Scope.Access == auth.AccessDeploy,
		Transport:      &apiTransport{api: m.api, from: r, slots: m.slots, session: mcpSession(r, claims, time.Now())},
		OnCall:         func(c mcpembed.Call) { m.record(r.Context(), claims, c, readOnly) },
	}
}

// mcpSession is the agent session the tools' API calls are recorded under:
// the client's own X-Kuso-Session, else one per token and day, since this
// endpoint keeps no session of its own between requests.
func mcpSession(r *http.Request, claims *auth.Claims, now time.Time) string {
	if _, s, ok := actor.ParseSession(r.Header.Get(actor.SessionHeader)); ok {
		return s
	}
	id := claims.ID
	if id == "" {
		id = claims.UserID
	}
	if len(id) > 12 {
		id = id[:12]
	}
	if _, s, ok := actor.ParseSession("mcp:" + now.UTC().Format("20060102") + "-" + id); ok {
		return s
	}
	return "mcp:" + now.UTC().Format("20060102")
}

// record audits every tool call that could change something; the API calls
// it makes write their own rows too. Reads go to the log, like API reads.
func (m *mcpServer) record(ctx context.Context, claims *auth.Claims, c mcpembed.Call, readOnly bool) {
	var args struct {
		Project string `json:"project"`
		Service string `json:"service"`
	}
	_ = json.Unmarshal(c.Arguments, &args)
	tool, project, service := clipArg(c.Tool), clipArg(args.Project), clipArg(args.Service)
	m.logger.Info("mcp tool", "tool", tool, "user", claims.Username, "project", project, "service", service, "readOnly", readOnly)
	if !c.Writes || m.audit == nil {
		return
	}
	outcome := "called"
	switch {
	case readOnly:
		outcome = "refused (read-only)"
	case c.Failed && c.Code != "":
		outcome = "failed (" + c.Code + ")"
	case c.Failed:
		outcome = "failed"
	}
	// The project is whatever the client typed: its audit trail only takes
	// rows from callers who can open it.
	if project != "" {
		sees, err := m.canSee(ctx, claims, project)
		if err != nil {
			outcome += fmt.Sprintf(" on project %q (the caller's access to it could not be checked)", project)
		} else if !sees {
			outcome += fmt.Sprintf(" on project %q, which the caller can't open,", project)
		}
		if !sees {
			project, service = "", ""
		}
	}
	m.audit.Log(ctx, audit.Entry{
		User: claims.UserID, Severity: "warn", Action: "mcp.tool", Pipeline: project, App: service, Resource: "mcp",
		Message: fmt.Sprintf("MCP tool %s %s with %s", tool, outcome, claims.Scope),
	})
}

// canSee is asked after the call: a client that hung up meanwhile must not
// keep its row out of the project's trail.
func (m *mcpServer) canSee(ctx context.Context, claims *auth.Claims, project string) (bool, error) {
	if auth.CallerIsInstanceAdmin(claims) {
		return true, nil
	}
	if m.db == nil {
		return false, errors.New("no database")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	tenancy, err := m.db.ListUserTenancyCached(ctx, claims.UserID)
	return err == nil && auth.CallerProjectRole(claims, tenancy, project) != "", err
}

// clipArg keeps a client's string short and printable for a log line.
func clipArg(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
	if rs := []rune(s); len(rs) > 63 {
		s = string(rs[:63])
	}
	return s
}

// apiTransport answers a tool's API calls by running them through the
// router, as the client the MCP request came from.
type apiTransport struct {
	api   http.Handler
	from  *http.Request
	slots chan struct{}
	// session is sent as X-Kuso-Session on every call.
	session string
}

func (t *apiTransport) RoundTrip(req *http.Request) (resp *http.Response, err error) {
	if !strings.HasPrefix(req.URL.Path, "/api/") {
		return nil, fmt.Errorf("mcp: refusing a request outside the API: %s", req.URL.Path)
	}
	if t.slots != nil {
		queue := time.NewTimer(mcpQueue)
		defer queue.Stop()
		select {
		case t.slots <- struct{}{}:
			defer func() { <-t.slots }()
		case <-req.Context().Done():
			return nil, req.Context().Err()
		case <-queue.C:
			const body = `{"error":"the server is busy with other MCP calls, retry shortly"}`
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
				Header: http.Header{"Retry-After": {"1"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req,
			}, nil
		}
	}
	// Not derived from the request's context, which carries the MCP
	// request's own route and claims; only its cancellation carries over.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer context.AfterFunc(req.Context(), cancel)()

	in := req.Clone(ctx)
	in.RequestURI = req.URL.RequestURI()
	in.Host, in.RemoteAddr = t.from.Host, t.from.RemoteAddr
	if in.Body == nil {
		in.Body = http.NoBody
	}
	for _, h := range []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-Ip"} {
		if v := t.from.Header.Values(h); len(v) > 0 {
			in.Header[h] = v
		}
	}
	if t.session != "" {
		in.Header.Set(actor.SessionHeader, t.session)
	}
	// This is not a net/http goroutine, so nothing above recovers a panic
	// the router lets through (http.ErrAbortHandler).
	defer func() {
		if p := recover(); p != nil {
			resp, err = nil, errors.New("the API request was aborted")
		}
	}()
	w := &memResponse{header: http.Header{}}
	t.api.ServeHTTP(w, in)
	if w.overflow {
		return nil, fmt.Errorf("the answer is larger than %d MiB", mcpMaxAnswer>>20)
	}
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return &http.Response{
		Status: http.StatusText(w.status), StatusCode: w.status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: w.header, Body: io.NopCloser(&w.body), ContentLength: int64(w.body.Len()), Request: req,
	}, nil
}

// memResponse collects one response.
type memResponse struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	overflow bool
}

func (w *memResponse) Header() http.Header { return w.header }

func (w *memResponse) WriteHeader(code int) {
	if w.status == 0 && code >= 200 {
		w.status = code
	}
}

func (w *memResponse) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if w.overflow || w.body.Len()+len(b) > mcpMaxAnswer {
		w.overflow = true
		return 0, errors.New("response too large")
	}
	return w.body.Write(b)
}
