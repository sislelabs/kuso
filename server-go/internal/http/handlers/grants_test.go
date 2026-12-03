package handlers_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	httpsrv "kuso/server/internal/http"
)

// Grant-management endpoints are admin-only (user:write). These tests
// exercise the auth gate + request validation end-to-end through the
// real router. PG-backed; skip without KUSO_TEST_PG_DSN.

func newGrantsServer(t *testing.T) (http.Handler, *db.DB, *auth.Issuer) {
	t.Helper()
	d := openHandlerTestDB(t)
	iss, _ := auth.NewIssuer("test-secret", time.Hour)
	r := httpsrv.NewRouter(httpsrv.Deps{DB: d, Issuer: iss, Logger: slog.Default()})
	return r, d, iss
}

func seedGrantsUser(t *testing.T, d *db.DB, id string) {
	t.Helper()
	if _, err := d.ExecContext(context.Background(), `
INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, "createdAt", "updatedAt")
VALUES ($1, $2, $3, 'h', false, true, 'local', NOW(), NOW())`, id, id, id+"@x"); err != nil {
		t.Fatalf("seed user %s: %v", id, err)
	}
}

func do(t *testing.T, r http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	} else {
		rdr = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rdr)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr
}

func TestGrants_NoAuth_401(t *testing.T) {
	r, _, _ := newGrantsServer(t)
	for _, rt := range []struct{ m, p string }{
		{http.MethodPut, "/api/users/u1/instance-role"},
		{http.MethodPut, "/api/groups/g1/instance-role"},
		{http.MethodGet, "/api/projects/p1/grants"},
		{http.MethodPost, "/api/projects/p1/grants"},
		{http.MethodDelete, "/api/projects/p1/grants/x"},
	} {
		rr := do(t, r, rt.m, rt.p, "", "")
		if rr.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: code=%d want 401", rt.m, rt.p, rr.Code)
		}
	}
}

func TestGrants_NonAdmin_403(t *testing.T) {
	r, _, iss := newGrantsServer(t)
	// A token with no instance perms (the v2 non-admin JWT shape).
	tok := mintToken(t, iss, "viewer-user")
	rr := do(t, r, http.MethodPost, "/api/projects/p1/grants", tok, `{"userId":"u1","role":"editor"}`)
	if rr.Code != http.StatusForbidden {
		t.Errorf("non-admin add grant: code=%d want 403", rr.Code)
	}
}

func TestGrants_AddListRemove_HappyPath(t *testing.T) {
	r, d, iss := newGrantsServer(t)
	seedGrantsUser(t, d, "alice")
	admin := mintToken(t, iss, "admin", auth.PermSettingsAdmin, auth.PermUserWrite)

	// Add a direct user grant with an editor override.
	rr := do(t, r, http.MethodPost, "/api/projects/p1/grants", admin, `{"userId":"alice","role":"editor"}`)
	if rr.Code != http.StatusOK {
		t.Fatalf("add grant: code=%d body=%s", rr.Code, rr.Body.String())
	}
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &added); err != nil || added.ID == "" {
		t.Fatalf("add grant: bad response %s (err %v)", rr.Body.String(), err)
	}

	// Granting doesn't sign alice out.
	if wm, err := d.UserTokenWatermark(context.Background(), "alice"); err != nil || !wm.IsZero() {
		t.Errorf("a grant ended alice's sessions (watermark %v, %v)", wm, err)
	}

	// List shows it.
	rr = do(t, r, http.MethodGet, "/api/projects/p1/grants", admin, "")
	if rr.Code != http.StatusOK {
		t.Fatalf("list grants: code=%d", rr.Code)
	}
	var listed struct {
		Grants []db.ProjectGrant `json:"grants"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &listed); err != nil {
		t.Fatalf("list decode: %v", err)
	}
	if len(listed.Grants) != 1 || listed.Grants[0].UserID != "alice" || listed.Grants[0].RoleOverride != db.ProjectRoleEditor {
		t.Fatalf("listed grants = %+v, want one alice/editor grant", listed.Grants)
	}

	// Remove it.
	rr = do(t, r, http.MethodDelete, "/api/projects/p1/grants/"+added.ID, admin, "")
	if rr.Code != http.StatusNoContent {
		t.Fatalf("remove grant: code=%d body=%s", rr.Code, rr.Body.String())
	}
	if ten, err := d.ListUserTenancyCached(context.Background(), "alice"); err != nil || len(ten.ProjectMemberships) != 0 {
		t.Errorf("access outlived its grant: %+v %v", ten, err)
	}
	rr = do(t, r, http.MethodGet, "/api/projects/p1/grants", admin, "")
	_ = json.Unmarshal(rr.Body.Bytes(), &listed)
	if len(listed.Grants) != 0 {
		t.Fatalf("after remove, grants = %+v, want empty", listed.Grants)
	}
}

func TestGrants_AddGrant_Validation(t *testing.T) {
	r, _, iss := newGrantsServer(t)
	admin := mintToken(t, iss, "admin", auth.PermSettingsAdmin, auth.PermUserWrite)

	cases := []struct {
		name string
		body string
	}{
		{"neither grantee", `{"role":"editor"}`},
		{"both grantees", `{"userId":"u1","groupId":"g1","role":"editor"}`},
		{"invalid role", `{"userId":"u1","role":"superuser"}`},
	}
	for _, tc := range cases {
		rr := do(t, r, http.MethodPost, "/api/projects/p1/grants", admin, tc.body)
		if rr.Code != http.StatusBadRequest {
			t.Errorf("%s: code=%d want 400 (body %s)", tc.name, rr.Code, rr.Body.String())
		}
	}
}

func TestGrants_SetUserInstanceRole_Validation(t *testing.T) {
	r, d, iss := newGrantsServer(t)
	seedGrantsUser(t, d, "bob")
	admin := mintToken(t, iss, "admin", auth.PermSettingsAdmin, auth.PermUserWrite)

	// Valid.
	rr := do(t, r, http.MethodPut, "/api/users/bob/instance-role", admin, `{"role":"editor"}`)
	if rr.Code != http.StatusNoContent {
		t.Errorf("set valid role: code=%d body=%s", rr.Code, rr.Body.String())
	}
	// Invalid role rejected.
	rr = do(t, r, http.MethodPut, "/api/users/bob/instance-role", admin, `{"role":"wizard"}`)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("set invalid role: code=%d want 400", rr.Code)
	}
	// Unknown user → 404.
	rr = do(t, r, http.MethodPut, "/api/users/ghost/instance-role", admin, `{"role":"viewer"}`)
	if rr.Code != http.StatusNotFound {
		t.Errorf("set role on missing user: code=%d want 404", rr.Code)
	}
}

// A grant takes an environment limit, refuses production, keeps the limit
// when a re-grant doesn't mention it, and the audit row says what it was.
func TestGrants_Environments(t *testing.T) {
	d := openHandlerTestDB(t)
	iss, _ := auth.NewIssuer("test-secret", time.Hour)
	r := httpsrv.NewRouter(httpsrv.Deps{DB: d, Issuer: iss, Logger: slog.Default(), Audit: &audit.Service{DB: d, Enabled: true}})
	seedGrantsUser(t, d, "alice")
	admin := mintToken(t, iss, "admin", auth.PermSettingsAdmin, auth.PermUserWrite)
	post := func(body string) *httptest.ResponseRecorder {
		return do(t, r, http.MethodPost, "/api/projects/p1/grants", admin, body)
	}
	for _, bad := range []string{`["production"]`, `[""]`, `["a,b"]`, `["Staging"]`} {
		if rr := post(`{"userId":"alice","role":"editor","environments":` + bad + `}`); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", bad, rr.Code, rr.Body)
		}
	}
	if rr := post(`{"userId":"alice","role":"editor","environments":["staging","qa"]}`); rr.Code != http.StatusOK ||
		!strings.Contains(rr.Body.String(), `"environments":["qa","staging"]`) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if rr := post(`{"userId":"alice","role":"admin"}`); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if rr := do(t, r, http.MethodGet, "/api/projects/p1/grants", admin, ""); !strings.Contains(rr.Body.String(), `"roleOverride":"admin","environments":["qa","staging"]`) {
		t.Errorf("list: %s", rr.Body)
	}
	a := do(t, r, http.MethodGet, "/api/users/alice/access", admin, "")
	if !strings.Contains(a.Body.String(), `"role":"","limited":[{"project":"p1","role":"admin","environments":["qa","staging"]}]`) {
		t.Errorf("access: %s", a.Body)
	}
	if rr := post(`{"userId":"alice","role":"admin","environments":[]}`); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if rr := do(t, r, http.MethodGet, "/api/projects/p1/grants", admin, ""); !strings.Contains(rr.Body.String(), `"environments":[]`) {
		t.Errorf("list after lifting: %s", rr.Body)
	}
	rows, err := d.QueryContext(t.Context(), `SELECT message FROM "Audit" WHERE action = 'project.grant.add' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var msgs []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		msgs = append(msgs, m)
	}
	for i, want := range []string{"environments qa, staging", "environment limit unchanged", "every environment"} {
		if len(msgs) != 3 || !strings.Contains(msgs[i], want) {
			t.Errorf("audit rows %q, want %q", msgs, want)
		}
	}
}

// A project grant and its removal show in the project's audit, the one
// `kuso audit --app <project>` reads.
func TestGrants_AuditedOnTheProject(t *testing.T) {
	d := openHandlerTestDB(t)
	iss, _ := auth.NewIssuer("test-secret", time.Hour)
	r := httpsrv.NewRouter(httpsrv.Deps{DB: d, Issuer: iss, Logger: slog.Default(), Audit: &audit.Service{DB: d, Enabled: true}})
	seedGrantsUser(t, d, "alice")
	admin := mintToken(t, iss, "admin", auth.PermSettingsAdmin, auth.PermUserWrite)
	rr := do(t, r, http.MethodPost, "/api/projects/p1/grants", admin, `{"userId":"alice","role":"editor"}`)
	var added struct{ ID string }
	if err := json.Unmarshal(rr.Body.Bytes(), &added); rr.Code != http.StatusOK || err != nil || added.ID == "" {
		t.Fatalf("add: %d %s", rr.Code, rr.Body)
	}
	if rr := do(t, r, http.MethodDelete, "/api/projects/p1/grants/"+added.ID, admin, ""); rr.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rr.Code, rr.Body)
	}
	rr = do(t, r, http.MethodGet, "/api/audit?project=p1", admin, "")
	var out struct {
		Audit []struct{ Action string }
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &out); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("audit: %d %s", rr.Code, rr.Body)
	}
	got := map[string]bool{}
	for _, e := range out.Audit {
		got[e.Action] = true
	}
	for _, want := range []string{"project.grant.add", "project.grant.remove"} {
		if !got[want] {
			t.Errorf("project audit has no %s: %s", want, rr.Body)
		}
	}
}
