package http

import (
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"

	"kuso/server/internal/db"
	"kuso/server/internal/serverstate"
)

// r6 M1: a database that accepts connections and never answers must not
// hold readyz past its budget, or kubelet's probe times out and drains every
// replica.
func TestReadyz_HungDBAnswersWithinBudget(t *testing.T) {
	stubPollerClock(t, 0, false)
	resetDBCheck(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = c.Close() })
		}
	}()
	raw, err := sql.Open("postgres", "postgres://u:p@"+ln.Addr().String()+"/x?sslmode=disable&connect_timeout=5")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	for i := range 2 {
		start := time.Now()
		rec := httptest.NewRecorder()
		readyz(Deps{DB: &db.DB{DB: raw}})(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if took := time.Since(start); took > 1500*time.Millisecond {
			t.Fatalf("probe %d took %s", i, took)
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("readyz = %d (%s)", rec.Code, rec.Body.String())
		}
	}
}

// r5 M3: with the control-plane database unreachable the replica stays
// ready (reads come from the informer cache) and reports the database.
func TestReadyz_DBDownStaysReady(t *testing.T) {
	stubPollerClock(t, 0, false)
	resetDBCheck(t)
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	raw, err := sql.Open("postgres", "postgres://u:p@127.0.0.1:1/x?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	rec := httptest.NewRecorder()
	readyz(Deps{DB: &db.DB{DB: raw}})(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("readyz = %d (%s), want 200", rec.Code, rec.Body.String())
	}
	var body struct{ Checks map[string]string }
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body.Checks["db"] != "unavailable" {
		t.Errorf("checks = %v", body.Checks)
	}
	if !serverstate.DBUnavailable() {
		t.Error("outage not recorded")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	WatchDB(ctx, Deps{}, time.Second)
}

// A handler's 500 during the outage reads as the database outage; a 200, a
// 404, and any 500 once the database is back pass through unchanged.
func TestDBUnavailableMW(t *testing.T) {
	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	h := dbUnavailableMW(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/fail":
			http.Error(w, "pq: connection refused", http.StatusInternalServerError)
		case "/api/missing":
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	do := func(path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		return rec
	}
	serverstate.SetDBUnavailable(true)
	rec := do("/api/fail")
	var env map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if rec.Code != http.StatusServiceUnavailable || env["code"] != "db_unavailable" {
		t.Fatalf("outage 500 -> %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("/api/projects"); rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true}` || rec.Header().Get(dbStateHeader) != "unavailable" {
		t.Errorf("cache read -> %d %s %v", rec.Code, rec.Body.String(), rec.Header())
	}
	if rec := do("/api/missing"); rec.Code != http.StatusNotFound {
		t.Errorf("404 -> %d", rec.Code)
	}
	// A handler that writes only to the cluster would succeed with no
	// audit row; the change is refused before it runs.
	for _, m := range []string{http.MethodPut, http.MethodPost, http.MethodPatch, http.MethodDelete} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(m, "/api/projects", nil))
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "changes are paused") {
			t.Errorf("%s during the outage -> %d %s", m, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/api/github/webhook", "/api/webhooks/github", "/api/hooks/deploy/p/s/tok"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("hook %s during the outage -> %d %s; a paused push is never redelivered", path, rec.Code, rec.Body.String())
		}
	}
	serverstate.SetDBUnavailable(false)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/api/projects", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("PUT with the database up -> %d", rec.Code)
	}
	if rec := do("/api/fail"); rec.Code != http.StatusInternalServerError {
		t.Errorf("500 with the database up -> %d", rec.Code)
	}
}

// resetDBCheck forgets the last check, and at the end waits out one still
// running so the next test starts clean.
func resetDBCheck(t *testing.T) {
	t.Helper()
	lastDBCheck.Store(nil)
	t.Cleanup(func() {
		for deadline := time.Now().Add(10 * time.Second); dbChecking.Load() && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		lastDBCheck.Store(nil)
		serverstate.SetDBUnavailable(false)
	})
}
