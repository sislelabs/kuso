package http

import (
	"context"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// personRig is the env scope rig over a real database:
//
//	member   admin of alpha, through a group, on qa and staging only
//	nonprod  admin of alpha on every environment but production
//	stager   admin of alpha on staging only
//	mixed    viewer of alpha, and admin on qa and staging
//	former   had a limited grant that names no environment
//	editor, padmin, viewer   hold that role on every environment
//	qaeditor editor on qa only
func personRig(t *testing.T) (*envScopeRig, *db.DB) {
	t.Helper()
	return personRigWith(t, nil)
}

func personRigWith(t *testing.T, with func(*Deps)) (*envScopeRig, *db.DB) {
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
	ctx := t.Context()
	if _, err := d.ExecContext(ctx, `TRUNCATE "User", "UserGroup", "ProjectGrant", "Audit" CASCADE`); err != nil {
		t.Fatal(err)
	}
	d.EvictAllTenancy()
	for _, u := range []string{"member", "nonprod", "stager", "mixed", "former", "editor", "padmin", "viewer", "qaeditor", "owner"} {
		if _, err := d.ExecContext(ctx, `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
			VALUES ($1, $2, $3, 'h', true, 'local', NOW(), NOW())`, u, u, u+"@example.com"); err != nil {
			t.Fatal(err)
		}
	}
	for _, grp := range []string{"devs", "readers"} {
		if err := d.CreateGroup(ctx, grp, grp, ""); err != nil {
			t.Fatal(err)
		}
	}
	for user, grp := range map[string]string{"member": "devs", "mixed": "readers"} {
		if err := d.AddUserToGroup(ctx, user, grp); err != nil {
			t.Fatal(err)
		}
	}
	grant := func(user, grp string, role db.ProjectRole, envs ...string) {
		t.Helper()
		if _, err := d.SetProjectGrant(ctx, "alpha", user, grp, role, &envs); err != nil {
			t.Fatal(err)
		}
	}
	grant("", "devs", db.ProjectRoleAdmin, "qa", "staging")
	grant("nonprod", "", db.ProjectRoleAdmin, auth.EnvNonProduction)
	grant("stager", "", db.ProjectRoleAdmin, "staging")
	grant("", "readers", db.ProjectRoleViewer)
	grant("mixed", "", db.ProjectRoleAdmin, "qa", "staging")
	grant("editor", "", db.ProjectRoleEditor)
	grant("padmin", "", db.ProjectRoleAdmin)
	grant("viewer", "", db.ProjectRoleViewer)
	grant("qaeditor", "", db.ProjectRoleEditor, "qa")
	if err := d.SetUserInstanceRole(ctx, "owner", db.InstanceRoleAdmin); err != nil {
		t.Fatal(err)
	}
	grant("former", "", db.ProjectRoleAdmin, "qa")
	if _, err := d.ExecContext(ctx, `UPDATE "ProjectGrant" SET environments = NULL WHERE "userId" = 'former'`); err != nil {
		t.Fatal(err)
	}
	return newEnvScopeRigWith(t, d, with), d
}

// editorsMayEditProduction sets the instance setting.
func (g *envScopeRig) editorsMayEditProduction(on bool) {
	g.iss.SetProductionPolicy(func(context.Context) (bool, error) { return on, nil })
}

// session is a login of user; a scope makes it one of their API tokens.
func (g *envScopeRig) session(t *testing.T, user string, s *auth.TokenScope) string {
	t.Helper()
	tok, err := g.iss.Sign(auth.Claims{UserID: user, Username: user, Scope: s})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// TestEnvLimitedPersonCannotTouchProduction is
// TestEnvLimitedTokenCannotTouchProduction for people: every route of the
// real router that names a project, WebSockets included, called by someone
// whose grant covers qa and staging, must answer 403 and change nothing.
func TestEnvLimitedPersonCannotTouchProduction(t *testing.T) {
	g, _ := personRig(t)
	rules, scoped := auth.EnvRoutes(), auth.ScopedRoutes()
	toks := map[string]string{
		"member":       g.session(t, "member", nil),
		"nonprod":      g.session(t, "nonprod", nil),
		"member token": g.session(t, "member", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}),
	}
	checked := 0
	for _, rt := range walkRoutes(t, g.r) {
		key := rt.String()
		if !strings.Contains(rt.pattern, "{project}") && rules[key] != auth.EnvNamed ||
			slices.Contains(publicRoutes, key) || strings.HasPrefix(rt.pattern, "/api/me/") {
			continue
		}
		rule := rules[key]
		if rule == auth.EnvMetadata {
			if rt.method != http.MethodGet {
				t.Errorf("%s changes something and is open as metadata", key)
			}
			continue
		}
		for name, tok := range toks {
			try := func(path, body string) {
				w := call(g.r, tok, rt.method, path, body)
				// A production env CR that isn't there answers 404.
				if w.Code != http.StatusForbidden && !(w.Code == http.StatusNotFound && strings.HasPrefix(rt.pattern, "/api/kubernetes/")) {
					t.Errorf("%s: %s %s %s: %d %s", name, rt.method, path, body, w.Code, w.Body)
				}
				if wr := g.writes(); len(wr) > 0 {
					t.Errorf("%s: %s %s %s changed the cluster: %v", name, rt.method, path, body, wr)
				}
				checked++
			}
			seen := map[string]bool{}
			eachProductionRequest(rt.pattern, func(path, body string) {
				// Refused before the body is read.
				if rule == auth.EnvRefused && seen[path] {
					return
				}
				seen[path] = true
				try(path, body)
			})
			// Refused whatever it names: not one environment's.
			if rule == auth.EnvRefused {
				if _, ok := scoped[key]; !ok {
					try(fill(rt.pattern, map[string]string{"project": "alpha", "service": "web", "env": "qa", "addon": "db-qa"})+"?env=qa", "{}")
				}
			}
		}
	}
	if checked < 3000 {
		t.Fatalf("only %d requests checked", checked)
	}
}

// The same people get past the check for their environments, and someone
// limited to other ones does not.
func TestEnvLimitedPersonReachesTheirEnvironments(t *testing.T) {
	for _, user := range []string{"member", "nonprod", "mixed"} {
		g, _ := personRig(t)
		for _, c := range envReachable {
			if w := call(g.r, g.session(t, user, nil), c.method, c.path, c.body); w.Code == http.StatusForbidden {
				t.Errorf("%s: %s %s %s: %d %s", user, c.method, c.path, c.body, w.Code, w.Body)
			}
		}
	}
	g, _ := personRig(t)
	for _, c := range envReachable {
		for who, tok := range map[string]string{
			"former": g.session(t, "former", nil),
			// The token may reach qa, its owner only staging.
			"stager's qa token": g.session(t, "stager", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}),
			"stager":            g.session(t, "stager", nil),
			"read token":        g.session(t, "member", &auth.TokenScope{Access: auth.AccessRead}),
		} {
			if who == "stager" && !strings.Contains(c.path+c.body, "qa") || who == "read token" && (c.method == http.MethodGet || strings.HasSuffix(c.path, "/sql/query")) {
				continue
			}
			if w := call(g.r, tok, c.method, c.path, c.body); w.Code != http.StatusForbidden {
				t.Errorf("%s: %s %s %s: %d %s", who, c.method, c.path, c.body, w.Code, w.Body)
			}
		}
	}
}

// A role on every environment still counts next to a limited one: mixed
// reads production as a viewer and changes nothing there.
func TestEnvLimitedPersonKeepsUnlimitedRole(t *testing.T) {
	g, d := personRig(t)
	tok := g.session(t, "mixed", nil)
	for _, p := range []string{
		svcPath + "web/pods?env=production", svcPath + "web/logs/search?env=production",
		"/api/projects/alpha/logs/search", "/api/projects/alpha/errors/summary", svcPath + "web/runs",
		svcPath + "web/env?env=production", svcPath + "web/env?env=production&view=effective",
	} {
		if w := call(g.r, tok, http.MethodGet, p, ""); w.Code == http.StatusForbidden {
			t.Errorf("GET %s: %d %s", p, w.Code, w.Body)
		}
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", svcPath + "web/restart", `{}`},
		{"POST", svcPath + "web/builds", `{}`},
		{"POST", svcPath + "web/runs", `{"command":["true"]}`},
		{"PUT", svcPath + "web/envs/production/env-vars/FOO", `{"value":"x"}`},
		{"POST", svcPath + "web/secrets", `{"key":"FOO","value":"x"}`},
		{"PUT", svcPath + "web/envs/production/maintenance", `{"enabled":true}`},
		{"PATCH", svcPath + "web", `{"displayName":"x"}`},
		{"GET", "/api/projects/alpha/addons/db/sql/tables", ""},
		{"GET", "/ws/projects/alpha/services/web/terminal?env=qa", ""},
		{"GET", "/ws/projects/alpha/services/web/exec?env=qa", ""},
	} {
		if w := call(g.r, tok, c.method, c.path, c.body); w.Code != http.StatusForbidden {
			t.Errorf("%s %s %s: %d %s", c.method, c.path, c.body, w.Code, w.Body)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}

	// Lifting the limit, and narrowing it, apply to the session at once.
	restart := func() int {
		return call(g.r, g.session(t, "mixed", nil), "POST", svcPath+"web/restart", `{"env":"qa"}`).Code
	}
	if c := restart(); c == http.StatusForbidden {
		t.Errorf("restart qa: %d", c)
	}
	if _, err := d.SetProjectGrant(t.Context(), "alpha", "mixed", "", db.ProjectRoleAdmin, &[]string{"staging"}); err != nil {
		t.Fatal(err)
	}
	if c := restart(); c != http.StatusForbidden {
		t.Errorf("restart qa after the grant was narrowed: %d", c)
	}
}

// Answers for every project at once leave a project out that the caller
// reaches only on some environments; its name is still listed.
func TestEnvLimitedPersonFleetReads(t *testing.T) {
	g, _ := personRig(t)
	tok := g.session(t, "member", nil)
	rules := auth.EnvRoutes()
	for _, rt := range walkRoutes(t, g.r) {
		if rt.method != http.MethodGet || strings.Contains(rt.pattern, "{") || !strings.HasPrefix(rt.pattern, "/api/") ||
			slices.Contains(publicRoutes, rt.String()) || rules[rt.String()] == auth.EnvMetadata {
			continue
		}
		if w := call(g.r, tok, http.MethodGet, rt.pattern, ""); strings.Contains(w.Body.String(), "alpha") {
			t.Errorf("GET %s shows the project: %s", rt.pattern, w.Body)
		}
	}
	if w := call(g.r, tok, http.MethodGet, "/api/projects", ""); !strings.Contains(w.Body.String(), "alpha") {
		t.Errorf("GET /api/projects: %d %s", w.Code, w.Body)
	}
	w := call(g.r, tok, http.MethodGet, "/api/users/profile", "")
	if !strings.Contains(w.Body.String(), `"projectEnvironments":{"alpha":[{"project":"alpha","role":"admin","environments":["qa","staging"]}]}`) {
		t.Errorf("profile: %s", w.Body)
	}
}

// If the owner's access can't be read, no environment is in reach.
func TestEnvLimitUnreadableTenancy(t *testing.T) {
	g, _ := personRig(t)
	g.iss.SetTenancyResolver(func(context.Context, string) (db.GroupTenancy, error) {
		return db.GroupTenancy{}, context.DeadlineExceeded
	})
	for _, user := range []string{"member", "mixed"} {
		if w := call(g.r, g.session(t, user, nil), "POST", svcPath+"web/restart", `{"env":"qa"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", user, w.Code, w.Body)
		}
	}
}
