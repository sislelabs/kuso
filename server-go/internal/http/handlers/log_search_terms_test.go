package handlers

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

// Every q is searched, ORed, and echoed as terms so a client can tell this
// server from one that read only the first.
func TestLogSearchORsEveryQ(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	ldb := d.AsLogDB()
	now := time.Now()
	var lines []db.LogLine
	for _, l := range []string{"cron/export ran", "OOMKilled", "request ok"} {
		lines = append(lines, db.LogLine{Ts: now, Pod: "pod", Project: "p1", Service: "p1-web", Env: "production", Line: l})
	}
	if err := ldb.InsertLogLines(t.Context(), lines); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&LogSearchHandler{DB: d, LogDB: ldb, Logger: quietLogger(), Kube: f.k, Namespace: "kuso"}).Mount(r)
	req := httptest.NewRequest("GET", "/api/projects/p1/services/web/logs/search?q=cron/export&q=oomkilled", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "root"})))
	var resp struct {
		Terms []string     `json:"terms"`
		Lines []db.LogLine `json:"lines"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(resp.Lines) != 2 || len(resp.Terms) != 2 {
		t.Fatalf("want both terms' lines and both terms echoed, got %s", w.Body)
	}
}

// A since or until that can't be read is refused, like the sibling
// endpoints do, instead of returning the unfiltered page.
func TestLogSearchRefusesUnreadableBounds(t *testing.T) {
	t.Parallel()
	f := newEnvScopeFixture(t)
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	ldb := d.AsLogDB()
	if err := ldb.InsertLogLines(t.Context(), []db.LogLine{
		{Ts: time.Now(), Pod: "pod", Project: "p1", Service: "p1-web", Env: "production", Line: "request ok"},
	}); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&LogSearchHandler{DB: d, LogDB: ldb, Logger: quietLogger(), Kube: f.k, Namespace: "kuso"}).Mount(r)
	for query, want := range map[string]int{"since=banana": 400, "until=1+hour": 400, "since=1h": 200, "since=90d": 200, "": 200} {
		req := httptest.NewRequest("GET", "/api/projects/p1/services/web/logs/search?"+query, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(auth.WithClaimsForTest(req.Context(), &auth.Claims{UserID: "root"})))
		if w.Code != want {
			t.Errorf("%q: %d %s, want %d", query, w.Code, w.Body, want)
		}
	}
}
