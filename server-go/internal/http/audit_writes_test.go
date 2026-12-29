package http

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
)

// Every change a signed-in caller makes leaves an audit row, whether or not
// its handler writes one: each mutating route of the real router that
// answers 2xx must have added a row (UX L10: a per-environment variable set
// by an editor left none).
func TestEveryChangeIsAudited(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	tok := g.session(t, "owner", nil)
	count := func() int {
		var n int
		if err := d.QueryRowContext(t.Context(), `SELECT count(*) FROM "Audit"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	vars := map[string]string{"project": "alpha", "service": "web", "env": "qa", "name": "AUDIT_PROBE", "addon": "db-qa", "build": "b-qa", "run": "r-qa"}
	routes := walkRoutes(t, g.r)
	// Deletes last, so the project is still there for the rest.
	slices.SortStableFunc(routes, func(a, b route) int {
		return map[bool]int{true: 1, false: 0}[a.method == http.MethodDelete] - map[bool]int{true: 1, false: 0}[b.method == http.MethodDelete]
	})
	succeeded := 0
	for _, rt := range routes {
		switch rt.method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			continue
		}
		path := fill(rt.pattern, vars)
		probe, _ := http.NewRequest(rt.method, path, nil)
		if !mutates(probe) || personal(path) || strings.HasPrefix(path, "/api/auth/") {
			continue
		}
		before := count()
		w := call(g.r, tok, rt.method, path, `{}`)
		if w.Code >= 300 {
			continue
		}
		succeeded++
		if wrote := count() != before; wrote == probes[rt.method+" "+rt.pattern] {
			t.Errorf("%s %s answered %d: wrote an audit row %v, want %v", rt.method, rt.pattern, w.Code, wrote, !wrote)
		}
	}
	if succeeded < 20 {
		t.Errorf("only %d changes went through; the test isn't exercising handlers", succeeded)
	}
	t.Logf("%d changes went through", succeeded)
	// AUDITRAW: a route template is not a title; type the route in routeActions.
	rows, err := d.QueryContext(t.Context(), `SELECT DISTINCT action FROM "Audit" WHERE action LIKE 'api %'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		t.Errorf("audit row titled by its route: %q; add it to routeActions", a)
	}
	var msg string
	if err := d.QueryRowContext(t.Context(), `SELECT message FROM "Audit" WHERE action = 'service.update' AND app = 'web'`).Scan(&msg); err != nil || msg != "change the settings of web" {
		t.Errorf("service.update message = %q, %v", msg, err)
	}
}

func TestRouteActionsAreRoutes(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	have := map[string]bool{}
	for _, rt := range walkRoutes(t, g.r) {
		have[rt.method+" "+rt.pattern] = true
	}
	for route := range routeActions {
		if !have[route] {
			t.Errorf("routeActions names %q, which the router doesn't serve", route)
		}
	}
}

// UX L10: an editor's variable on one environment is in the project's trail.
// P5: a preview of staged changes runs the gates, writes nothing and leaves
// no audit row that reads like a change.
func TestServiceChangesDryRun(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	tok := g.session(t, "owner", nil)
	count := func() (n int) {
		if err := d.QueryRowContext(t.Context(), `SELECT count(*) FROM "Audit"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := count()
	w := call(g.r, tok, http.MethodPost, "/api/projects/alpha/services/web/changes?dryRun=true", `{"envSet":[{"name":"DRY_PROBE","value":"x"}]}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dryRun":true`) || !strings.Contains(w.Body.String(), `"action":"add"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if count() != before {
		t.Error("a dry run wrote an audit row")
	}
	w = call(g.r, tok, http.MethodGet, "/api/projects/alpha/services/web/env", "")
	if strings.Contains(w.Body.String(), "DRY_PROBE") {
		t.Errorf("a dry run set the variable: %s", w.Body)
	}
}

func TestEnvScopedVarIsAudited(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	tok := g.session(t, "editor", nil)
	for _, c := range []struct{ method, body, action string }{
		{"PUT", `{"value":"x"}`, "service.env.set"},
		{"DELETE", ``, "service.env.unset"},
	} {
		w := call(g.r, tok, c.method, "/api/projects/alpha/services/web/envs/qa/env-vars/API_KEY", c.body)
		if w.Code >= 300 {
			t.Fatalf("%s: %d %s", c.method, w.Code, w.Body)
		}
		var msg string
		if err := d.QueryRowContext(t.Context(), `SELECT message FROM "Audit" WHERE action = $1 AND pipeline = 'alpha' AND "user" = 'editor'`, c.action).Scan(&msg); err != nil {
			t.Fatalf("%s: no %s row: %v", c.method, c.action, err)
		}
		if !strings.Contains(msg, "API_KEY") || strings.Contains(msg, `"x"`) {
			t.Errorf("%s: message %q", c.method, msg)
		}
	}
}

// UX-L: opening a service's Settings probes its health paths; each probe
// wrote a row that read like a change, by someone who only looked.
func TestHealthProbeLeavesNoAuditRow(t *testing.T) {
	t.Parallel()
	_, d := personRig(t)
	r := chi.NewRouter()
	r.Use(auditWrites(&audit.Service{DB: d, Enabled: true}))
	ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }
	r.Post("/api/projects/{project}/services/{service}/healthcheck/test", ok)
	r.Post("/api/projects/{project}/services/{service}/restart", ok)
	rows := func() int {
		var n int
		if err := d.QueryRowContext(t.Context(), `SELECT count(*) FROM "Audit"`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for path, want := range map[string]int{
		"/api/projects/alpha/services/web/healthcheck/test": 0,
		"/api/projects/alpha/services/web/restart":          1,
	} {
		before := rows()
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, path, nil))
		if got := rows() - before; got != want {
			t.Errorf("POST %s wrote %d audit rows, want %d", path, got, want)
		}
	}
}
