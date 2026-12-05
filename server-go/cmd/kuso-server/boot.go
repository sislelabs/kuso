package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kuso/server/internal/httperr"
	"kuso/server/internal/version"
)

// Boot liveness windows. A process waiting for its database is healthy as
// long as it keeps trying: restarting it brings the database no closer, and
// a crashloop's backoff only delays serving once the database is back. A
// try is at most ~13 s apart (8 s ping + 5 s backoff), so a silence of
// bootAttemptStale means the wait itself is wedged. Once connected, the
// rest of boot (migrations, wiring) gets bootFinishBudget, the startup
// probe's old 5 minutes.
const (
	bootAttemptStale = 2 * time.Minute
	bootFinishBudget = 5 * time.Minute
)

// bootHandler answers on the listener while kuso-server boots: from the
// first line of main until the API router is wired. Before it, the
// listener only came up after the database connected, so a pod started
// during a database outage failed its startup probe and was killed after
// 5 minutes, and nothing said why it wasn't serving.
type bootHandler struct {
	now func() time.Time

	mu          sync.Mutex
	started     time.Time
	lastTry     time.Time
	connectedAt time.Time
}

func newBootHandler(now func() time.Time) *bootHandler {
	return &bootHandler{now: now, started: now()}
}

// attempt is told how each database connection try went.
func (b *bootHandler) attempt(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	b.lastTry = now
	if err == nil && b.connectedAt.IsZero() {
		b.connectedAt = now
	}
}

// state is "database" while waiting for it, "starting" after, and whether
// the process is still making progress.
func (b *bootHandler) state() (waitingFor string, live bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if !b.connectedAt.IsZero() {
		return "starting", now.Sub(b.connectedAt) < bootFinishBudget
	}
	last := b.lastTry
	if last.IsZero() {
		last = b.started
	}
	return "database", now.Sub(last) < bootAttemptStale
}

func (b *bootHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	waiting, live := b.state()
	msg := "kuso-server is starting; try again in a moment"
	if waiting == "database" {
		msg = "kuso-server is starting and waiting for its database: it can't reach its Postgres yet, and serves once it can"
	}
	switch r.URL.Path {
	case "/healthz":
		status, code := "starting", http.StatusOK
		if !live {
			status, code = "stuck", http.StatusServiceUnavailable
		}
		writeBootJSON(w, code, map[string]string{"status": status, "waitingFor": waiting, "version": version.Version()})
		return
	case "/readyz":
		db := "ok"
		if waiting == "database" {
			db = "waiting"
		}
		writeBootJSON(w, http.StatusServiceUnavailable, map[string]any{"status": "unready", "checks": map[string]string{"db": db, "boot": "starting"}})
		return
	}
	w.Header().Set("Retry-After", "10")
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		http.Error(w, msg, http.StatusServiceUnavailable)
		return
	}
	code := "server_not_ready"
	if waiting == "database" {
		w.Header().Set("X-Kuso-Db", "unavailable")
		code = httperr.DBUnavailableCode
	}
	httperr.WriteExtra(w, http.StatusServiceUnavailable, msg, code, nil)
}

func writeBootJSON(w http.ResponseWriter, code int, v any) {
	body, _ := json.Marshal(v)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// swapHandler lets the listener come up before the router exists.
type swapHandler struct{ h atomic.Pointer[http.Handler] }

func (s *swapHandler) set(h http.Handler) { s.h.Store(&h) }

func (s *swapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	(*s.h.Load()).ServeHTTP(w, r)
}
