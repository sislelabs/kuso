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
