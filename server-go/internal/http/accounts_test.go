package http

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// accountsRig is the real router with one instance admin, "root", who is in
// the admin group.
func accountsRig(t *testing.T) (*db.DB, func(method, path, body string) (int, string)) {
	t.Helper()
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, table := range []string{"User", "Role", "UserGroup", "ProjectGrant", "ChangeRequest", "UserTokenInvalidation"} {
		if _, err := d.Exec(`TRUNCATE "` + table + `" CASCADE`); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.BootstrapAdmin(t.Context(), "root", "root@x.io", "h"); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureAdminGroup(t.Context(), "root"); err != nil {
		t.Fatal(err)
	}
	u, err := d.FindUserByUsername(t.Context(), "root")
	if err != nil {
		t.Fatal(err)
	}
	g := newEnvScopeRigDB(t, d)
	return d, func(method, path, body string) (int, string) {
		tok, err := g.iss.Sign(auth.Claims{UserID: u.ID, Username: "root"})
		if err != nil {
			t.Fatal(err)
		}
		w := call(g.r, tok, method, strings.ReplaceAll(path, "{me}", u.ID), body)
		return w.Code, w.Body.String()
	}
}

func TestLastAdminCantBeRemoved(t *testing.T) {
	const group = "/api/groups/grp-bootstrap-admins"
	for name, c := range map[string]struct{ method, path, body string }{
		"delete account":      {"DELETE", "/api/users/id/{me}", ""},
		"leave group":         {"DELETE", group + "/members/{me}", ""},
		"delete group":        {"DELETE", group, ""},
		"group tenancy off":   {"PUT", group + "/tenancy", `{"instanceRole":"","projectMemberships":[]}`},
		"group instance role": {"PUT", group + "/instance-role", `{"role":"editor"}`},
	} {
		t.Run(name, func(t *testing.T) {
			d, do := accountsRig(t)
			if code, body := do(c.method, c.path, c.body); code != http.StatusConflict || !strings.Contains(body, "admin") {
				t.Fatalf("only admin: %d %s, want 409", code, body)
			}
			// With another admin around the same change is fine.
			if err := d.CreateUser(t.Context(), db.CreateUserInput{ID: "second", Username: "second", Email: "s@x.io", PasswordHash: "h", IsActive: true}); err != nil {
				t.Fatal(err)
			}
			if err := d.SetUserInstanceRole(t.Context(), "second", db.InstanceRoleAdmin); err != nil {
				t.Fatal(err)
			}
			if code, body := do(c.method, c.path, c.body); code != http.StatusNoContent {
				t.Fatalf("with a second admin: %d %s", code, body)
			}
		})
	}
}

func TestNewPasswordLength(t *testing.T) {
	_, do := accountsRig(t)
	for _, pw := range []string{"1", strings.Repeat("p", 73)} {
		if code, body := do("POST", "/api/users", `{"username":"a","email":"a@x.io","password":"`+pw+`"}`); code != http.StatusBadRequest {
			t.Errorf("create with %d characters: %d %s", len(pw), code, body)
		}
		if code, body := do("PUT", "/api/users/id/{me}/password", `{"password":"`+pw+`"}`); code != http.StatusBadRequest {
			t.Errorf("reset to %d characters: %d %s", len(pw), code, body)
		}
	}
	if code, body := do("POST", "/api/users", `{"username":"a","email":"a@x.io","password":"`+strings.Repeat("p", 72)+`"}`); code != http.StatusCreated {
		t.Errorf("72 characters: %d %s", code, body)
	}
}

func TestMembershipOfUnknownUserOrGroup(t *testing.T) {
	_, do := accountsRig(t)
	const group = "/api/groups/grp-bootstrap-admins/members/"
	for _, c := range [][3]string{
		{"POST", group + "nobody", ""},
		{"POST", "/api/groups/nope/members/{me}", ""},
		{"DELETE", group + "nobody", ""},
		{"DELETE", "/api/groups/nope/members/{me}", ""},
		{"POST", "/api/projects/alpha/grants", `{"userId":"nobody","role":"viewer"}`},
		{"POST", "/api/projects/alpha/grants", `{"groupId":"nope","role":"viewer"}`},
	} {
		if code, body := do(c[0], c[1], c[2]); code != http.StatusNotFound {
			t.Errorf("%s %s %s: %d %s, want 404", c[0], c[1], c[2], code, body)
		}
	}
}

// An app on a sibling subdomain can send the session cookie, so signing out
// checks the origin like every other change does.
func TestLogoutChecksTheOrigin(t *testing.T) {
	g, _, _ := binRig(t)
	tok := g.session(t, "owner", nil)
	for origin, want := range map[string]int{"https://app.example.com": http.StatusForbidden, "http://example.com": http.StatusNoContent} {
		req := httptest.NewRequest(http.MethodPost, "http://example.com/api/auth/logout", nil)
		req.Header.Set("Origin", origin)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		w := httptest.NewRecorder()
		g.r.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("logout from %s: %d %s, want %d", origin, w.Code, w.Body, want)
		}
	}
}
