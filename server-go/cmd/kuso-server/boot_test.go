package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type bootClock struct{ t time.Time }

func (c *bootClock) now() time.Time { return c.t }

func bootGet(t *testing.T, h http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

// A kuso-server started while its Postgres is down used to have no listener
// until the database answered: the startup probe killed it after 5 minutes,
// over and over, and callers only saw "no replica is in service". Booting,
// it stays live while it keeps trying, never ready, and says why.
func TestBootWaitingForDatabase(t *testing.T) {
	t.Parallel()
	clk := &bootClock{t: time.Unix(1_000_000, 0)}
	b := newBootHandler(clk.now)
	refused := errors.New("connection refused")

	for i := 0; i < 60; i++ { // 10 minutes of failed tries, 10 s apart
		clk.t = clk.t.Add(10 * time.Second)
		b.attempt(refused)
		if rec := bootGet(t, b, "/healthz"); rec.Code != http.StatusOK {
			t.Fatalf("after %s of retries /healthz = %d, want 200: restarting doesn't bring the database back", time.Duration(i+1)*10*time.Second, rec.Code)
		}
	}
	if rec := bootGet(t, b, "/readyz"); rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"db":"waiting"`) {
		t.Fatalf("/readyz = %d %s, want 503 naming the database", rec.Code, rec.Body)
	}
	rec := bootGet(t, b, "/api/projects")
	var env struct{ Error, Code string }
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if rec.Code != http.StatusServiceUnavailable || env.Code != "db_unavailable" || !strings.Contains(env.Error, "waiting for its database") ||
		rec.Header().Get("X-Kuso-Db") != "unavailable" {
		t.Fatalf("/api answer = %d %s (X-Kuso-Db %q)", rec.Code, rec.Body, rec.Header().Get("X-Kuso-Db"))
	}

	// The wait itself wedged: no try for bootAttemptStale.
	clk.t = clk.t.Add(bootAttemptStale)
	if rec := bootGet(t, b, "/healthz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("no try for %s: /healthz = %d, want 503", bootAttemptStale, rec.Code)
	}
}

func TestBootAfterDatabaseConnects(t *testing.T) {
	t.Parallel()
	clk := &bootClock{t: time.Unix(1_000_000, 0)}
	b := newBootHandler(clk.now)
	b.attempt(nil)
	clk.t = clk.t.Add(time.Minute)
	if rec := bootGet(t, b, "/healthz"); rec.Code != http.StatusOK {
		t.Fatalf("migrating: /healthz = %d", rec.Code)
	}
	rec := bootGet(t, b, "/api/projects")
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("X-Kuso-Db") != "" || !strings.Contains(rec.Body.String(), "server_not_ready") {
		t.Fatalf("connected: /api answer = %d %s (X-Kuso-Db %q)", rec.Code, rec.Body, rec.Header().Get("X-Kuso-Db"))
	}
	// Boot that never finishes after connecting is a wedged process.
	clk.t = clk.t.Add(bootFinishBudget)
	if rec := bootGet(t, b, "/healthz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("boot unfinished %s after connecting: /healthz = %d, want 503", bootFinishBudget, rec.Code)
	}
}

func TestSwapHandlerServesTheRouterOnceSet(t *testing.T) {
	t.Parallel()
	s := &swapHandler{}
	s.set(newBootHandler(time.Now))
	if rec := bootGet(t, s, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("booting /readyz = %d", rec.Code)
	}
	s.set(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }))
	if rec := bootGet(t, s, "/readyz"); rec.Code != http.StatusTeapot {
		t.Fatalf("after set /readyz = %d, want the router's answer", rec.Code)
	}
}
