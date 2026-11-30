package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/reqlog"
)

// RequestsHandler serves the HTTP request log (internal/reqlog).
type RequestsHandler struct {
	DB     *db.DB
	LogDB  *db.LogDB
	Kube   *kube.Client
	Logger *slog.Logger
	// Namespace is the home namespace, to resolve a limited token's env.
	Namespace string

	mu      sync.Mutex
	state   requestCollection
	stateAt time.Time
}

// requestCollection tells the reader whether requests are being recorded,
// so an empty list isn't read as "no traffic".
type requestCollection struct {
	Enabled bool `json:"enabled"`
	// Reason when not enabled: "disabled" (KUSO_REQUEST_LOG=off),
	// "access-log-off" (Traefik writes none), "unknown".
	Reason string `json:"reason,omitempty"`
	// ErrorsOnly: Traefik logs only errors and slow requests.
	ErrorsOnly  bool  `json:"errorsOnly,omitempty"`
	SlowMs      int64 `json:"slowMs"`
	SampleEvery int   `json:"sampleEvery"`
	MaxPerMin   int   `json:"maxPerMin"`
}

const requestStateTTL = time.Minute

func (h *RequestsHandler) collection(ctx context.Context) requestCollection {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.stateAt.IsZero() && time.Since(h.stateAt) < requestStateTTL {
		return h.state
	}
	cfg := reqlog.LoadConfig()
	c := requestCollection{SlowMs: cfg.Slow.Milliseconds(), SampleEvery: cfg.SampleEvery, MaxPerMin: cfg.MaxPerMin}
	dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	st, err := reqlog.Detect(dctx, h.Kube)
	cancel()
	switch {
	case !cfg.Enabled:
		c.Reason = "disabled"
	case err != nil || !st.Found:
		c.Reason = "unknown"
	case !st.Enabled:
		c.Reason = "access-log-off"
	default:
		c.Enabled, c.ErrorsOnly = true, st.ErrorsOnly
	}
	h.state, h.stateAt = c, time.Now()
	return c
}

func (h *RequestsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/requests", h.Service)
	r.Get("/api/projects/{project}/requests", h.Project)
}

func (h *RequestsHandler) Service(w http.ResponseWriter, r *http.Request) {
	h.list(w, r, chi.URLParam(r, "project"), chi.URLParam(r, "service"))
}

func (h *RequestsHandler) Project(w http.ResponseWriter, r *http.Request) {
	h.list(w, r, chi.URLParam(r, "project"), "")
}

func (h *RequestsHandler) list(w http.ResponseWriter, r *http.Request, project, service string) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	service, env, ok := storedEnvFilter(ctx, w, h.Kube, h.Namespace, project, service, r.URL.Query().Get("env"))
	if !ok {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if service != "" {
		service = kube.ServiceFQN(project, service)
	}
	q, err := requestQuery(r.URL.Query())
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if h.LogDB == nil {
		writeErr(w, http.StatusServiceUnavailable, "request log storage not configured")
		return
	}
	q.Project, q.Service, q.Env = project, service, env
	rows, err := h.LogDB.SearchHTTPRequests(ctx, q)
	if errors.Is(err, db.ErrLogSearchTooBroad) || errors.Is(err, context.DeadlineExceeded) {
		writeErr(w, http.StatusUnprocessableEntity, "search too broad: narrow the time range or pick a service")
		return
	}
	if err != nil {
		h.Logger.Error("request log", "err", err)
		writeErr(w, http.StatusInternalServerError, "request search failed")
		return
	}
	if len(rows) == 0 && q.BeforeID <= 0 && !requireParent(ctx, w, h.Kube, h.Namespace, project, service) {
		return
	}
	resp := map[string]any{"requests": rows}
	if q.BeforeID <= 0 {
		resp["collection"] = h.collection(ctx)
	}
	if len(rows) > 0 && len(rows) == db.ClampLogLimit(q.Limit) {
		resp["nextBeforeId"] = rows[len(rows)-1].ID
	}
	writeJSON(w, http.StatusOK, resp)
}

// requestQuery reads the filters. A filter that can't be read is an error:
// dropping it would answer a different question than the one asked.
func requestQuery(v url.Values) (db.HTTPRequestQuery, error) {
	q := db.HTTPRequestQuery{Env: v.Get("env"), Method: v.Get("method"), Path: v.Get("path")}
	for _, n := range []struct {
		key string
		dst *int64
	}{{"minMs", &q.MinMs}, {"maxMs", &q.MaxMs}, {"beforeId", &q.BeforeID}} {
		if s := v.Get(n.key); s != "" {
			x, err := strconv.ParseInt(s, 10, 64)
			if err != nil || x < 0 {
				return q, fmt.Errorf("%s must be a number", n.key)
			}
			*n.dst = x
		}
	}
	if s := v.Get("limit"); s != "" {
		x, err := strconv.Atoi(s)
		if err != nil || x <= 0 {
			return q, errors.New("limit must be a positive number")
		}
		q.Limit = x
	}
	for _, n := range []struct {
		key string
		dst *time.Time
	}{{"since", &q.Since}, {"until", &q.Until}} {
		if s := v.Get(n.key); s != "" {
			if *n.dst = parseTs(s); n.dst.IsZero() {
				return q, fmt.Errorf("%s must be a time or a lookback like 1h or 7d", n.key)
			}
		}
	}
	var err error
	q.Status, err = parseStatusFilter(v.Get("status"))
	return q, err
}

// parseStatusFilter reads "500", "5xx", "400-404" or a comma list of them.
func parseStatusFilter(s string) ([]db.StatusRange, error) {
	var out []db.StatusRange
	for _, part := range strings.Split(s, ",") {
		part = strings.ToLower(strings.TrimSpace(part))
		if part == "" {
			continue
		}
		var lo, hi int
		var err, err2 error
		if class, ok := strings.CutSuffix(part, "xx"); ok {
			lo, err = strconv.Atoi(class)
			lo, hi = lo*100, lo*100+99
		} else if a, b, ok := strings.Cut(part, "-"); ok {
			lo, err = strconv.Atoi(a)
			hi, err2 = strconv.Atoi(b)
		} else {
			lo, err = strconv.Atoi(part)
			hi = lo
		}
		if err != nil || err2 != nil || lo < 100 || hi > 599 || lo > hi {
			return nil, fmt.Errorf("status %q: use a code (502), a class (5xx) or a range (400-404)", part)
		}
		if out = append(out, db.StatusRange{Min: lo, Max: hi}); len(out) > 20 {
			return nil, errors.New("too many status values")
		}
	}
	return out, nil
}
