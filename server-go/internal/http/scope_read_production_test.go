package http

import (
	"net/http"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/testsh"
)

// A token limited to qa and staging that also reads production answers
// production's status, logs, crash and events, and stays refused on every
// other route that names production: each write, variable values and
// secrets, SQL and the shell. Its own environments keep their writes.
func TestReadProductionTokenOnlyReadsProduction(t *testing.T) {
	testsh.SkipUnderRace(t)
	g := newEnvScopeRigWith(t, &db.DB{}, shellDefault(t))
	rules := auth.EnvRoutes()
	tok := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}, ReadProduction: true})

	for key := range auth.ScopedRoutes() {
		method, pattern, _ := strings.Cut(key, " ")
		if rules[key] == auth.EnvMetadata {
			continue
		}
		reads := auth.ProductionReadRoute(method, pattern)
		eachProductionRequest(pattern, func(path, body string) {
			refused, w := g.do(tok, method, path, body)
			if !reads && !refused {
				t.Errorf("%s %s %s: %d %s, want the scope to refuse it", key, path, body, w.Code, w.Body)
			}
			if wr := g.writes(); len(wr) > 0 {
				t.Errorf("%s %s %s changed the cluster: %v", key, path, body, wr)
			}
		})
	}

	for _, key := range []string{
		"GET /api/projects/{project}/services/{service}/env",
		"GET /api/projects/{project}/addons/{addon}/sql/tables",
		"GET /api/projects/{project}/addons/{addon}/sql/rows",
		"POST /api/projects/{project}/addons/{addon}/sql/query",
		"POST /api/projects/{project}/services/{service}/exec",
		"GET /ws/projects/{project}/services/{service}/exec",
		"PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}",
		"POST /api/projects/{project}/services/{service}/restart",
	} {
		method, pattern, _ := strings.Cut(key, " ")
		if auth.ProductionReadRoute(method, pattern) {
			t.Errorf("%s is open to a token that reads production", key)
		}
	}

	for _, path := range []string{
		"/api/projects/alpha/services/web/env?env=production",
		"/api/projects/alpha/addons/db/sql/tables",
		"/api/projects/alpha/addons/db/sql/rows?table=t",
	} {
		if refused, w := g.do(tok, http.MethodGet, path, ""); !refused {
			t.Errorf("GET %s: %d %s, want the scope to refuse it", path, w.Code, w.Body)
		}
	}
	for _, p := range []string{"logs", "crash", "events", "errors", "pods"} {
		path := "/api/projects/alpha/services/web/" + p + "?env=production"
		if refused, w := g.do(tok, http.MethodGet, path, ""); refused {
			t.Errorf("GET %s: %d %s, want production readable", path, w.Code, w.Body)
		}
	}
	old := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}})
	if refused, w := g.do(old, http.MethodGet, "/api/projects/alpha/services/web/logs?env=production", ""); !refused {
		t.Errorf("a token without ReadProduction read production: %d %s", w.Code, w.Body)
	}
	if _, w := g.do(tok, http.MethodPost, svcPath+"web/restart", `{"env":"qa"}`); w.Code != http.StatusInternalServerError {
		t.Errorf("restart qa: %d %s, want it past the environment check", w.Code, w.Body)
	}
}
