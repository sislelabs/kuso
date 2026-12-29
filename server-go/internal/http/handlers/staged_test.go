package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

func stagedRouter(h *ProjectsHandler) http.Handler {
	r := chi.NewRouter()
	r.Get("/api/projects/{project}/staged", h.ListStagedChanges)
	r.Delete("/api/projects/{project}/staged", h.DeleteStagedChanges)
	r.Put("/api/projects/{project}/staged/{service}", h.PutStagedChange)
	r.Delete("/api/projects/{project}/staged/{service}", h.DeleteStagedChanges)
	return r
}

func stagedDo(t *testing.T, h http.Handler, c *auth.Claims, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if c != nil {
		req = req.WithContext(auth.WithClaimsForTest(req.Context(), c))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Staged edits outlive the tab and show to teammates, but a secret value
// never reaches the table: the teammate (and the database) see only that
// one was staged.
func TestStagedChanges_SharedWithoutSecrets(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	if _, err := d.DB.Exec(`TRUNCATE TABLE "StagedChange"`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	h := stagedRouter(&ProjectsHandler{DB: d, Logger: slog.Default()})
	ana := &auth.Claims{UserID: "u-ana", Username: "ana", Permissions: []string{string(auth.PermSettingsAdmin)}}
	bo := &auth.Claims{UserID: "u-bo", Username: "bo", Permissions: []string{string(auth.PermSettingsAdmin)}}

	body := `{"env":{"set":[{"name":"LOG_LEVEL","value":"debug","before":"info","sensitive":false},
		{"name":"STRIPE_SECRET_KEY","value":"sk_live_abc","before":null,"sensitive":true}],"unset":[]}}`
	if rec := stagedDo(t, h, ana, http.MethodPut, "/api/projects/shop/staged/web", body); rec.Code != http.StatusOK {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	var raw string
	if err := d.DB.QueryRow(`SELECT "data"::text FROM "StagedChange" WHERE "project"='shop'`).Scan(&raw); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if strings.Contains(raw, "sk_live_abc") || !strings.Contains(raw, "debug") {
		t.Fatalf("stored row = %s; want the plain value kept and the secret gone", raw)
	}

	rec := stagedDo(t, h, bo, http.MethodGet, "/api/projects/shop/staged", "")
	var got struct {
		Changes []stagedChangeOut `json:"changes"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil || len(got.Changes) != 1 {
		t.Fatalf("teammate list: %d %s", rec.Code, rec.Body)
	}
	if c := got.Changes[0]; c.Mine || c.Username != "ana" || c.Service != "web" {
		t.Errorf("teammate sees %+v, want ana's change on web, not theirs", c)
	}

	// Bo's delete is Bo's own: Ana's change stays until Ana clears it.
	stagedDo(t, h, bo, http.MethodDelete, "/api/projects/shop/staged", "")
	if rec := stagedDo(t, h, ana, http.MethodGet, "/api/projects/shop/staged", ""); !strings.Contains(rec.Body.String(), `"mine":true`) {
		t.Errorf("a teammate's discard removed ana's change: %s", rec.Body)
	}
	if rec := stagedDo(t, h, ana, http.MethodPut, "/api/projects/shop/staged/web", `{}`); rec.Code != http.StatusNoContent {
		t.Errorf("clearing with an empty body: %d", rec.Code)
	}
	if rec := stagedDo(t, h, ana, http.MethodGet, "/api/projects/shop/staged", ""); strings.Contains(rec.Body.String(), `"web"`) {
		t.Errorf("cleared change still listed: %s", rec.Body)
	}

	// An editor can't read variable values anywhere else, so a teammate's
	// staged values reach them as names only.
	if rec := stagedDo(t, h, ana, http.MethodPut, "/api/projects/shop/staged/web", body); rec.Code != http.StatusOK {
		t.Fatalf("put again: %d", rec.Code)
	}
	seedUserWithProjectRole(t, d, "u-ed", "shop", db.ProjectRoleEditor)
	ed := &auth.Claims{UserID: "u-ed", Username: "ed"}
	if rec := stagedDo(t, h, ed, http.MethodGet, "/api/projects/shop/staged", ""); rec.Code != http.StatusOK ||
		strings.Contains(rec.Body.String(), "debug") || strings.Contains(rec.Body.String(), `"info"`) || !strings.Contains(rec.Body.String(), "LOG_LEVEL") {
		t.Errorf("editor list: %d %s; want LOG_LEVEL without its values", rec.Code, rec.Body)
	}

	// Without a role on the project there's nothing to see.
	stranger := &auth.Claims{UserID: "u-x", Username: "x"}
	if rec := stagedDo(t, h, stranger, http.MethodGet, "/api/projects/shop/staged", ""); rec.Code != http.StatusForbidden {
		t.Errorf("stranger list: %d, want 403", rec.Code)
	}
}
