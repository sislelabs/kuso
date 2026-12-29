package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/golang-jwt/jwt/v5"

	"kuso/server/internal/db"
)

func TestNewTokenScope(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		access   string
		projects []string
		want     string // "" means an unrestricted token
	}{
		{"", nil, ""},
		{"full", nil, ""},
		{"read", nil, "read access"},
		{"deploy", []string{"b", "a", "b"}, "deploy access, limited to a, b"},
		{"", []string{"a"}, "full access, limited to a"},
	} {
		s, err := NewTokenScope(c.access, c.projects, nil, false, false)
		if err != nil {
			t.Fatalf("%+v: %v", c, err)
		}
		if c.want == "" {
			if s != nil {
				t.Errorf("%+v: got %v, want no scope", c, s)
			}
			continue
		}
		if s.String() != c.want {
			t.Errorf("%+v: got %q, want %q", c, s, c.want)
		}
	}
	// An empty or malformed project must be an error: dropping it would
	// leave a list that means "every project".
	for _, bad := range []struct {
		access   string
		projects []string
	}{{"admin", nil}, {"READ", nil}, {"read", []string{""}}, {"read", []string{"a/b"}}, {"read", []string{"*"}}, {"read", []string{"%61"}}} {
		if _, err := NewTokenScope(bad.access, bad.projects, nil, false, false); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("%+v: err = %v, want ErrInvalidScope", bad, err)
		}
	}
	if s, err := NewTokenScope("read", nil, nil, true, false); err != nil || !s.Data || s.String() != "read access, with data" {
		t.Errorf("read with data: %v, %v", s, err)
	}
	for _, a := range []string{"", "full", "deploy"} {
		if _, err := NewTokenScope(a, nil, nil, true, false); !errors.Is(err, ErrInvalidScope) {
			t.Errorf("%q with data: err = %v, want ErrInvalidScope", a, err)
		}
	}
}

func TestScopedTokenClaims(t *testing.T) {
	t.Parallel()
	iss, _ := NewIssuer("test-secret", 0)
	plain, _ := iss.Sign(Claims{UserID: "u", Permissions: []string{"settings:admin"}})
	parts := strings.Split(plain, ".")
	if body, _ := jwt.NewParser().DecodeSegment(parts[1]); strings.Contains(string(body), "scope") {
		t.Errorf("unscoped claims changed: %s", body)
	}
	c, err := iss.Verify(plain)
	if err != nil || c.Scope != nil || len(c.Permissions) != 1 {
		t.Fatalf("plain token: %+v, %v", c, err)
	}

	scope := &TokenScope{Access: AccessRead, Projects: []string{"a"}}
	tok, _ := iss.Sign(Claims{UserID: "u", Permissions: []string{"settings:admin"}, Scope: scope})
	c, err = iss.Verify(tok)
	if err != nil || c.Scope == nil || c.Scope.String() != scope.String() || len(c.Permissions) != 0 {
		t.Fatalf("scoped token: %+v, %v", c, err)
	}
	iss.SetPermissionResolver(func(_ context.Context, _ *Claims) ([]string, bool) { return []string{"settings:admin"}, true })
	iss.ResolvePermissions(t.Context(), c)
	if len(c.Permissions) != 0 {
		t.Errorf("live permissions restored instance admin: %v", c.Permissions)
	}

	// A server from before scopes looks the kid up verbatim and must fail.
	hdr, _, err := jwt.NewParser().ParseUnverified(tok, &Claims{})
	if err != nil || hdr.Header["kid"] == KeyID("test-secret") {
		t.Errorf("scoped token kid %v would verify on an older server", hdr.Header["kid"])
	}
	// The kid and the claim must agree.
	for _, forged := range []struct {
		kid   string
		scope *TokenScope
	}{{KeyID("test-secret"), scope}, {KeyID("test-secret") + scopedKidSuffix, nil}} {
		j := jwt.NewWithClaims(jwt.SigningMethodHS256, Claims{UserID: "u", Scope: forged.scope})
		j.Header["kid"] = forged.kid
		s, _ := j.SignedString([]byte("test-secret"))
		if _, err := iss.Verify(s); err == nil {
			t.Errorf("kid %q with scope %v verified", forged.kid, forged.scope)
		}
	}

	ticket, _ := iss.SignWSTicket(*c, "/ws/projects/a/services/s/logs")
	tc, err := iss.Verify(ticket)
	if err != nil || tc.Scope == nil || tc.Scope.String() != scope.String() {
		t.Fatalf("ticket lost the scope: %+v, %v", tc, err)
	}
}

func TestCallerProjectRoleCapsToScope(t *testing.T) {
	t.Parallel()
	admin := db.GroupTenancy{InstanceRole: db.InstanceRoleAdmin}
	viewer := db.GroupTenancy{ProjectMemberships: []db.ProjectMembership{{Project: "a", Role: db.ProjectRoleViewer}}}
	scoped := func(a Access, ps ...string) *Claims { return &Claims{Scope: &TokenScope{Access: a, Projects: ps}} }
	for _, c := range []struct {
		name    string
		claims  *Claims
		tenancy db.GroupTenancy
		project string
		want    db.ProjectRole
	}{
		{"session", &Claims{}, admin, "a", db.ProjectRoleAdmin},
		{"read of an admin", scoped(AccessRead), admin, "a", db.ProjectRoleViewer},
		{"deploy of an admin", scoped(AccessDeploy), admin, "a", db.ProjectRoleEditor},
		{"full of an admin, listed", scoped(AccessFull, "a"), admin, "a", db.ProjectRoleAdmin},
		{"full of an admin, other", scoped(AccessFull, "a"), admin, "b", ""},
		{"deploy of a viewer grants nothing", scoped(AccessDeploy), viewer, "a", db.ProjectRoleViewer},
		{"read of a viewer, no grant", scoped(AccessRead), viewer, "b", ""},
		{"unknown access", scoped("admin"), admin, "a", ""},
	} {
		if got := CallerProjectRole(c.claims, c.tenancy, c.project); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for _, p := range []Permission{PermSecretsRead, PermSecretsWrite, PermShellExec, PermSQLRead, PermProjectWrite, PermAddonsWrite} {
		for _, a := range []Access{AccessRead, AccessDeploy} {
			// A read token of an admin runs its read-only SQL.
			if a == AccessRead && p == PermSQLRead {
				continue
			}
			if CallerHasProjectPerm(scoped(a), admin, "a", p) {
				t.Errorf("%s token of an admin holds %s", a, p)
			}
		}
	}
	if !CallerHasProjectPerm(scoped(AccessDeploy), admin, "a", PermServicesWrite) {
		t.Error("deploy token lost services:write")
	}
	if CallerIsInstanceAdmin(&Claims{Permissions: []string{"settings:admin"}, Scope: &TokenScope{Access: AccessFull}}) {
		t.Error("scoped token kept the instance admin bypass")
	}
}

// The check reads the route chi matched, so a spelling of the path that
// reaches a handler is judged as that handler's route.
func TestScopeFollowsTheMatchedRoute(t *testing.T) {
	t.Parallel()
	iss, _ := NewIssuer("test-secret", 0)
	tok, _ := iss.Sign(Claims{UserID: "u", Scope: &TokenScope{Access: AccessRead, Projects: []string{"a"}}})
	r := chi.NewRouter()
	reached := ""
	ok := func(_ http.ResponseWriter, r *http.Request) { reached = chi.URLParam(r, "project") }
	r.Group(func(r chi.Router) {
		r.Use(iss.Middleware())
		r.Get("/api/projects/{project}", ok)
		r.Delete("/api/projects/{project}", ok)
		r.Get("/api/projects/{project}/services/{service}/files", ok)
		r.Get("/api/projects/{project}/future", ok)
	})
	for _, c := range []struct {
		method, target string
		want           int
	}{
		{"GET", "/api/projects/a", 200},
		{"GET", "/api/projects/b", 403},
		{"DELETE", "/api/projects/a", 403},
		{"GET", "/api/projects/%61", 403},
		{"GET", "/api/projects/a%2F..%2Fb", 403},
		{"GET", "/api/projects/%2e%2e", 403},
		{"GET", "/api/projects/a/", 404},
		{"GET", "/api/projects//a", 404},
		{"GET", "/api/projects/a/services/s/files", 403},
		{"GET", "/api/projects/a/services/s/%66iles", 404},
		{"GET", "/api/projects/a/future", 403},
		{"POST", "/api/projects/a", 405},
	} {
		reached = ""
		req := httptest.NewRequest(c.method, c.target, nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s %s: %d, want %d (%s)", c.method, c.target, w.Code, c.want, w.Body)
		}
		if reached != "" && reached != "a" {
			t.Errorf("%s %s reached project %q", c.method, c.target, reached)
		}
	}
	// The cookie carries the same claims.
	req := httptest.NewRequest("GET", "/api/projects/b", nil)
	req.AddCookie(&http.Cookie{Name: LegacySessionCookieName, Value: tok})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "includes project") {
		t.Errorf("cookie: %d %s", w.Code, w.Body)
	}
	// Outside chi there is no matched route, so nothing is allowed.
	w = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/api/projects/a", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	iss.Middleware()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(w, req)
	if w.Code != 403 {
		t.Errorf("unrouted request: %d, want 403", w.Code)
	}
}

func TestCheckWSPath(t *testing.T) {
	t.Parallel()
	read := &Claims{Scope: &TokenScope{Access: AccessRead, Projects: []string{"a"}}}
	full := &Claims{Scope: &TokenScope{Access: AccessFull, Projects: []string{"a"}}}
	for _, c := range []struct {
		claims *Claims
		path   string
		ok     bool
	}{
		{&Claims{}, "/ws/projects/b/services/s/terminal", true},
		{read, "/ws/projects/a/services/s/logs", true},
		{read, "/ws/projects/b/services/s/logs", false},
		{read, "/ws/projects/a/services/s/terminal", false},
		{read, "/ws/projects/a/addons/d/portforward", false},
		{read, "/ws/projects//services/s/logs", false},
		{read, "/ws/projects/a/services/s/logs/", false},
		{full, "/ws/projects/a/services/s/terminal", true},
		{full, "/ws/projects/b/services/s/terminal", false},
		{full, "/ws/projects/a/addons/d/portforward", true},
		{full, "/ws/projects/b/addons/d/portforward", false},
	} {
		if err := c.claims.CheckWSPath(c.path); (err == nil) != c.ok {
			t.Errorf("%v %s: %v, want ok=%v", c.claims.Scope, c.path, err, c.ok)
		}
	}
}
