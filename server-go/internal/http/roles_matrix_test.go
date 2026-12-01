package http

import (
	"net/http"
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
	"POST /api/projects/{project}/services/{service}/envs/{env}/runs",
	"POST /api/projects/{project}/services/{service}/runs",
	"PUT /api/projects/{project}/env-isolation",
}

// Project routes open to nobody below instance admin or user:write.
var instanceOnlyProjectRoutes = []string{
	"DELETE /api/projects/{project}/addons/{addon}/public-tcp",
	"DELETE /api/projects/{project}/grants/{grantId}",
	"POST /api/projects/{project}/addons/{addon}/public-tcp",
	"POST /api/projects/{project}/grants",
}

// routeBody satisfies what handlers check before the role.
const routeBody = `{"name":"x","key":"K","value":"v","command":["a"],"branch":"main","confirm":"db","targetTime":"2026-01-01T00:00:00Z","into":"x2","newName":"x3","enabled":true,"domains":[],"mode":"on","query":"select 1"}`

// Every mutating project route, called as every project role: nobody outside
// the project and no viewer gets past one or changes the cluster, and what
// an editor may call is exactly testdata/editor_routes.txt. A new route
// fails until it is put on the right side.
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
	do := func(who string, rt route) int {
		p := fill(rt.pattern, map[string]string{"project": "alpha", "service": "web", "env": "production", "addon": "db",
			"build": "b-prod", "run": "r-prod", "name": "FOO", "volume": "data"})
		return call(g.r, toks[who], rt.method, p, routeBody).Code
	}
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
		}
	}
	raw, err := os.ReadFile("testdata/editor_routes.txt")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Split(strings.TrimSpace(string(raw)), "\n")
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
