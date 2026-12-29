package http

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// Project routes that refuse an editor: they read secrets, run code of the
// caller's choice, or decide who may.
var projectAdminRoutes = []string{
	"DELETE /api/projects/{project}/services/{service}/files",
	"PUT /api/projects/{project}/services/{service}/files",
	"DELETE /api/projects/{project}",
	"DELETE /api/projects/{project}/addons/{addon}/pitr/archive",
	"DELETE /api/projects/{project}/addons/{addon}/sql/rows",
	"PATCH /api/projects/{project}/addons/{addon}/sql/rows",
	"PATCH /api/projects/{project}/services/{service}/crons/{name}",
	"POST /api/projects/{project}/addons/{addon}/reattach",
	"POST /api/projects/{project}/addons/{addon}/rotate-password",
	"POST /api/projects/{project}/addons/{addon}/s3/revoke-previous",
	"POST /api/projects/{project}/addons/{addon}/s3/rotate-credentials",
	"POST /api/projects/{project}/addons/{addon}/sql/query",
	"POST /api/projects/{project}/addons/{addon}/sql/rows",
	"POST /api/projects/{project}/env-isolation/stamp",
	"POST /api/projects/{project}/export",
	"PATCH /api/projects/{project}/services/{service}", // with a command, as here
	"POST /api/projects/{project}/services",            // likewise
	"POST /api/projects/{project}/services/{service}/crons",
	"POST /api/projects/{project}/services/{service}/exec",
	"POST /api/projects/{project}/services/{service}/envs/{env}/runs",
	"POST /api/projects/{project}/services/{service}/rehearsals",
	"POST /api/projects/{project}/services/{service}/runs",
	"PUT /api/projects/{project}/env-isolation",
	// In production or with its data; editors may in other environments
	// (editor_other_routes.txt).
	"POST /api/projects/{project}/sandboxes",
	"POST /api/projects/{project}/sandboxes/{sandbox}/exec",
	"POST /api/projects/{project}/sandboxes/{sandbox}/extend",
	"DELETE /api/projects/{project}/sandboxes/{sandbox}",
}

// Project routes open to nobody below instance admin or user:write.
var instanceOnlyProjectRoutes = []string{
	"DELETE /api/projects/{project}/addons/{addon}/public-tcp",
	"DELETE /api/projects/{project}/grants/{grantId}",
	"POST /api/projects/{project}/addons/{addon}/harden-role",
	"POST /api/projects/{project}/addons/{addon}/public-tcp",
	"POST /api/projects/{project}/grants",
}

// routeBody satisfies what handlers check before the role.
const routeBody = `{"name":"x","key":"K","value":"v","command":["a"],"branch":"main","confirm":"db","targetTime":"2026-01-01T00:00:00Z","into":"x2","newName":"x3","enabled":true,"domains":[],"mode":"on","query":"select 1"}`

// Every mutating project route, called as every project role: nobody outside
// the project and no viewer gets past one or changes the cluster, and what
// an editor may call is exactly
//
//	testdata/editor_production_routes.txt on production,
//	testdata/editor_other_routes.txt      on a non-production environment,
//	testdata/editor_routes.txt            with editorsMayEditProduction on.
//
// A new route fails until it is put on the right side of each.
func TestProjectRouteMinimumRoles(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	for _, q := range []string{`TRUNCATE "User" CASCADE`, `TRUNCATE "ProjectGrant" CASCADE`} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	g := newEnvScopeRigDB(t, d)
	open := false
	g.iss.SetProductionPolicy(func(context.Context) (bool, error) { return open, nil })
	toks := map[string]string{}
	for who, grant := range map[string]struct {
		project string
		role    db.ProjectRole
	}{
		"outsider": {"other", db.ProjectRoleAdmin},
		"viewer":   {"alpha", db.ProjectRoleViewer},
		"editor":   {"alpha", db.ProjectRoleEditor},
	} {
		if _, err := d.Exec(`INSERT INTO "User" (id, username, email, password, "twoFaEnabled", "isActive", provider, "createdAt", "updatedAt")
			VALUES ($1, $1, $1, 'h', false, true, 'local', NOW(), NOW())`, who); err != nil {
			t.Fatal(err)
		}
		if _, err := d.AddProjectGrant(t.Context(), grant.project, who, "", grant.role); err != nil {
			t.Fatal(err)
		}
		if toks[who], err = g.iss.Sign(auth.Claims{UserID: who, Username: who}); err != nil {
			t.Fatal(err)
		}
	}
	var routes []route
	for _, rt := range allRoutes(t, g.r) {
		switch {
		case rt.method == http.MethodGet || rt.method == http.MethodHead || rt.method == http.MethodOptions:
		case !strings.HasPrefix(rt.pattern, "/api/projects/{project}"):
		case strings.HasPrefix(rt.pattern, "/api/projects/{project}/addons/{addon}/webui") && rt.method != http.MethodPost:
			// One handler for every method.
		default:
			routes = append(routes, rt)
		}
	}
	slices.SortStableFunc(routes, func(a, b route) int {
		last := func(r route) int {
			if r.method == http.MethodDelete {
				return 1
			}
			return 0
		}
		return last(a) - last(b)
	})
	if len(routes) < 100 {
		t.Fatalf("only %d mutating project routes mounted", len(routes))
	}
	production := map[string]string{"project": "alpha", "service": "web", "env": "production", "addon": "db",
		"build": "b-prod", "run": "r-prod", "name": "FOO", "volume": "data", "sandbox": "s-prod"}
	other := map[string]string{"project": "alpha", "service": "web-staging", "env": "staging", "addon": "db-qa",
		"build": "b-staging", "run": "r-qa", "name": "FOO", "volume": "data", "sandbox": "s-qa"}
	// A cron route finds the cron {name} names, of the environment the
	// vars are about.
	fresh := func(vars map[string]string, rt route) {
		g = newEnvScopeRigDB(t, d)
		g.iss.SetProductionPolicy(func(context.Context) (bool, error) { return open, nil })
		if !strings.Contains(rt.pattern, "/crons/{name}") {
			return
		}
		env := "staging"
		if vars["env"] == "production" {
			env = "production"
		}
		seedCron(t, g, "alpha-"+vars["service"]+"-"+vars["name"], "alpha-"+vars["service"], env, "cron-secrets")
		seedCron(t, g, "alpha-"+vars["name"], "", env, "cron-secrets")
	}
	on := func(who string, rt route, vars map[string]string) *httptest.ResponseRecorder {
		v := maps.Clone(vars)
		target := "?"
		switch {
		case vars["env"] == "production" && strings.Contains(rt.pattern, "/env-groups/{name}"):
			v["name"] = "production"
		case vars["env"] == "production" && strings.HasSuffix(rt.pattern, "/{project}/envs/{env}"):
			v["env"] = "alpha-web-production"
		case vars["env"] == "staging":
			target = "?env=staging&" // the query of a volume's backup
			switch {
			case strings.Contains(rt.pattern, "/env-groups/{name}"):
				v["name"] = "staging"
			case strings.HasSuffix(rt.pattern, "/{project}/envs/{env}"):
				v["env"] = "alpha-web-staging-production"
			case strings.Contains(rt.pattern, "/envs/{env}"):
				v["service"], v["env"] = "web", "qa"
			}
		}
		return callKnown(g.r, toks[who], rt.method, fill(rt.pattern, v)+target, routeBody)
	}
	do := func(who string, rt route) int { return on(who, rt, production).Code }
	for _, rt := range routes {
		for _, who := range []string{"outsider", "viewer"} {
			code := do(who, rt)
			// A project's revisions exist for a caller only if it may see them.
			hidden := code == http.StatusNotFound && strings.Contains(rt.pattern, "/revisions/")
			if code != http.StatusForbidden && !hidden && !preRoleRoutes[rt.String()] {
				t.Errorf("%s as %s: %d, want 403", rt, who, code)
			}
			if w := g.writes(); len(w) > 0 {
				t.Errorf("%s as %s changed the cluster: %v", rt, who, w)
			}
			// The role before the body: a bad one tells them nothing either.
			if code := call(g.r, toks[who], rt.method, fill(rt.pattern, production), "x").Code; code != http.StatusForbidden {
				t.Errorf("%s as %s with a bad body: %d, want 403", rt, who, code)
			}
		}
	}
	lines := func(file string) []string {
		raw, err := os.ReadFile("testdata/" + file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	for _, tc := range []struct {
		file string
		vars map[string]string
	}{{"editor_production_routes.txt", production}, {"editor_other_routes.txt", other}} {
		want := lines(tc.file)
		for _, rt := range routes {
			fresh(tc.vars, rt)
			w := on("editor", rt, tc.vars)
			got := w.Code != http.StatusForbidden
			if want := slices.Contains(want, rt.String()); got != want {
				t.Errorf("%s: %s as editor: %d, allowed is %t\n  %s", tc.file, rt, w.Code, want, w.Body)
			}
			if !got && tc.vars["env"] == "production" && !slices.Contains(instanceOnlyProjectRoutes, rt.String()) &&
				!slices.Contains(projectAdminRoutes, rt.String()) && !strings.Contains(w.Body.String(), "production_admin_required") {
				t.Errorf("%s: %s doesn't say why: %s", tc.file, rt, w.Body)
			}
		}
		for _, r := range want {
			if !slices.ContainsFunc(routes, func(rt route) bool { return rt.String() == r }) {
				t.Errorf("%s: %s is gone", tc.file, r)
			}
		}
	}
	open = true
	fresh(production, route{})
	want := lines("editor_routes.txt")
	var got []string
	for _, rt := range routes {
		if do("editor", rt) != http.StatusForbidden {
			got = append(got, rt.String())
			if slices.Contains(projectAdminRoutes, rt.String()) || slices.Contains(instanceOnlyProjectRoutes, rt.String()) {
				t.Errorf("%s let an editor through", rt)
			}
		} else if !slices.Contains(projectAdminRoutes, rt.String()) && !slices.Contains(instanceOnlyProjectRoutes, rt.String()) && !slices.Contains(want, rt.String()) {
			t.Errorf("%s refuses editors: add it to projectAdminRoutes", rt)
		}
	}
	slices.Sort(got)
	for _, r := range got {
		if !slices.Contains(want, r) {
			t.Errorf("%s is open to editors: check that it can't read a secret or run code of the caller's choice, then add it to testdata/editor_routes.txt", r)
		}
	}
	for _, r := range want {
		if !slices.Contains(got, r) {
			t.Errorf("%s is in testdata/editor_routes.txt, but editors are refused or it is gone", r)
		}
	}
}

// preRoleRoutes answer before the role check in this rig: config-as-code
// and revisions aren't wired in it.
var preRoleRoutes = map[string]bool{
	"POST /api/projects/{project}/apply": true,
}
