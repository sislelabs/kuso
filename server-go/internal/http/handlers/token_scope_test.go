package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

func scopedClaims(user string, a auth.Access, projects ...string) *auth.Claims {
	// The admin permission stands in for a bug that fails to strip it.
	return &auth.Claims{UserID: user, Permissions: []string{string(auth.PermSettingsAdmin)},
		Scope: &auth.TokenScope{Access: a, Projects: projects}}
}

func seedInstanceAdmin(t *testing.T, d *db.DB, userID string) {
	t.Helper()
	seedUserNoGroup(t, d, userID)
	if _, err := d.ExecContext(context.Background(), `UPDATE "User" SET "instanceRole" = 'admin' WHERE id = $1`, userID); err != nil {
		t.Fatal(err)
	}
}

func TestCreateScopedToken(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedUserWithProjectRole(t, d, "member", "p1", db.ProjectRoleEditor)
	iss, _ := auth.NewIssuer("test-secret", time.Hour)
	h := &AdminHandler{DB: d, Issuer: iss, Logger: slog.Default()}
	post := func(c *auth.Claims, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/tokens/my", strings.NewReader(body))
		w := httptest.NewRecorder()
		h.CreateMyToken(w, r.WithContext(auth.WithClaimsForTest(r.Context(), c)))
		return w
	}
	member := &auth.Claims{UserID: "member", Username: "member"}

	for body, want := range map[string]string{
		`{"name":"a"}`:                                     "full access",
		`{"name":"b","access":"read"}`:                     "read access",
		`{"name":"c","access":"deploy","projects":["p1"]}`: "deploy access, limited to p1",
		`{"name":"d","access":"read","data":true}`:         "read access, with data",
	} {
		w := post(member, body)
		var resp createTokenResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != 200 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		c, err := iss.Verify(resp.Token)
		if err != nil || c.Scope.String() != want {
			t.Errorf("%s: scope %q, want %q (%v)", body, c.Scope, want, err)
		}
		if resp.Access == "" || !strings.HasPrefix(want, resp.Access) {
			t.Errorf("%s: answered access %q", body, resp.Access)
		}
		// The row is for display; changing it must not widen the token.
		if _, err := d.ExecContext(t.Context(), `UPDATE "Token" SET scope = '' WHERE id = $1`, c.ID); err != nil {
			t.Fatal(err)
		}
		if again, _ := iss.Verify(resp.Token); again.Scope.String() != want {
			t.Errorf("editing the row changed the scope to %q", again.Scope)
		}
	}
	for _, bad := range []string{
		`{"name":"x","access":"admin"}`,
		`{"name":"x","access":"read","projects":[""]}`,
		`{"name":"x","access":"read","projects":["p2"]}`,
		`{"name":"x","access":"deploy","data":true}`,
		`{"name":"x","data":true}`,
	} {
		if w := post(member, bad); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", bad, w.Code)
		}
	}
	for _, a := range []auth.Access{auth.AccessRead, auth.AccessDeploy, auth.AccessFull} {
		if w := post(scopedClaims("member", a, "p1"), `{"name":"x"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s-scoped caller minted a token: %d", a, w.Code)
		}
	}

	post(member, `{"name":"shown","access":"read","projects":["p1"]}`)
	r := httptest.NewRequest("GET", "/api/tokens/my", nil)
	w := httptest.NewRecorder()
	h.ListMyTokens(w, r.WithContext(auth.WithClaimsForTest(r.Context(), member)))
	var rows []struct {
		Name, Access string
		Projects     []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 5 {
		t.Fatalf("list: %s (%v)", w.Body, err)
	}
	if rows[0].Access != "read" || len(rows[0].Projects) != 1 || rows[1].Access != "full" {
		t.Errorf("list scopes: %+v", rows)
	}
}

// An instance admin's scoped token must not read secrets, write, or see
// projects outside its list, even if the route table let it through and
// its permissions were not stripped.
func TestScopedAdminTokenIsCapped(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	seedInstanceAdmin(t, d, "root")
	check := func(c *auth.Claims, project string, role db.ProjectRole) bool {
		ctx := auth.WithClaimsForTest(t.Context(), c)
		return requireProjectAccess(ctx, httptest.NewRecorder(), d, project, role)
	}
	read, deploy, full := scopedClaims("root", auth.AccessRead), scopedClaims("root", auth.AccessDeploy), scopedClaims("root", auth.AccessFull, "p1")
	for _, c := range []struct {
		name    string
		claims  *auth.Claims
		project string
		role    db.ProjectRole
		want    bool
	}{
		{"read views", read, "p1", db.ProjectRoleViewer, true},
		{"read edits", read, "p1", db.ProjectRoleEditor, false},
		{"deploy edits", deploy, "p1", db.ProjectRoleEditor, true},
		{"deploy admins", deploy, "p1", db.ProjectRoleAdmin, false},
		{"full admins its project", full, "p1", db.ProjectRoleAdmin, true},
		{"full views another", full, "p2", db.ProjectRoleViewer, false},
	} {
		if got := check(c.claims, c.project, c.role); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	for _, c := range []*auth.Claims{read, deploy} {
		ctx := auth.WithClaimsForTest(t.Context(), c)
		for _, p := range []auth.Permission{auth.PermSecretsRead, auth.PermSecretsWrite, auth.PermShellExec, auth.PermSQLRead} {
			if callerHasProjectPerm(ctx, d, "p1", p) {
				t.Errorf("%s token holds %s", c.Scope.Access, p)
			}
		}
		if readTokenOfSecretReader(ctx, d, "p1") {
			t.Errorf("%s token sees plain values", c.Scope.Access)
		}
	}
	data := scopedClaims("root", auth.AccessRead)
	data.Scope.Data = true
	ctx := auth.WithClaimsForTest(t.Context(), data)
	if !callerHasProjectPerm(ctx, d, "p1", auth.PermSQLRead) || !readTokenOfSecretReader(ctx, d, "p1") {
		t.Error("an admin's read token with data access can't run SQL or see plain values")
	}
	if callerHasProjectPerm(ctx, d, "p1", auth.PermSecretsRead) {
		t.Error("a read token with data access holds secrets:read")
	}

	h := &ProjectsHandler{Svc: newSummaryFake(), DB: d, Logger: slog.Default()}
	get := func(c *auth.Claims, f http.HandlerFunc, project string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/x", nil)
		rctx := chi.NewRouteContext()
		rctx.URLParams.Add("project", project)
		ctx := context.WithValue(auth.WithClaimsForTest(r.Context(), c), chi.RouteCtxKey, rctx)
		w := httptest.NewRecorder()
		f(w, r.WithContext(ctx))
		return w
	}
	for _, c := range []*auth.Claims{read, deploy} {
		w := get(c, h.Describe, "p1")
		if w.Code != 200 || !bytes.Contains(w.Body.Bytes(), []byte("API_KEY")) || bytes.Contains(w.Body.Bytes(), []byte("super-secret")) {
			t.Errorf("%s describe: %d, env value not masked: %s", c.Scope.Access, w.Code, w.Body)
		}
	}
	limited := scopedClaims("root", auth.AccessRead, "p1")
	if w := get(limited, h.List, ""); !strings.Contains(w.Body.String(), `"p1"`) || strings.Contains(w.Body.String(), `"p2"`) {
		t.Errorf("list not limited to p1: %s", w.Body)
	}
	if w := get(read, h.List, ""); !strings.Contains(w.Body.String(), `"p2"`) {
		t.Errorf("unlimited list misses p2: %s", w.Body)
	}
	ah := &AdminHandler{DB: d, Logger: slog.Default()}
	w := get(limited, ah.Profile, "")
	var prof struct {
		InstanceRole string
		AdminAll     bool
		ProjectRoles map[string]string
		Scope        *auth.TokenScope
	}
	if err := json.Unmarshal(w.Body.Bytes(), &prof); err != nil || w.Code != 200 {
		t.Fatalf("profile: %d %s", w.Code, w.Body)
	}
	if prof.InstanceRole != "" || prof.AdminAll || prof.ProjectRoles["p1"] != "viewer" || prof.Scope == nil {
		t.Errorf("profile overstates a scoped token: %s", w.Body)
	}
}
