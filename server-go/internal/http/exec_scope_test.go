package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/config"
	httphandlers "kuso/server/internal/http/handlers"
)

// kuso exec and kuso cp take the same tokens a run does. Past every check
// the rig has no pods, so the handler answers 503.
func TestExecScopedTokens(t *testing.T) {
	g, _ := personRigWith(t, shellDefault(t))
	const ws = "/ws/projects/alpha/services/"
	tok := func(user string, s auth.TokenScope) string { return g.session(t, user, &s) }
	for _, c := range []struct {
		name, tok, path string
		want            int
	}{
		{"project admin's token for the project", tok("padmin", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), ws + "web/exec", 503},
		{"project admin's deploy token", tok("padmin", auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}}), ws + "web/exec", 403},
		{"project admin's token for another project", tok("padmin", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"beta"}}), ws + "web/exec", 403},
		{"editor's token", tok("editor", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), ws + "web/exec", 403},
		{"staging token in staging", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}), ws + "web-staging/exec?env=staging", 503},
		{"staging token in production", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}), ws + "web/exec", 403},
		{"staging token through the clone", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}), ws + "web-staging/exec?env=alpha-web-production", 403},
		// qa's pods hold production's database credentials.
		{"qa token in qa", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), ws + "web/exec?env=qa", 403},
		{"person limited to staging", g.session(t, "member", nil), ws + "web-staging/exec?env=staging", 503},
	} {
		// The same request as one POST, for the MCP exec tool.
		path, env, _ := strings.Cut(c.path, "?env=")
		body := `{"command":["ls"],"env":"` + env + `"}`
		for _, w := range []*httptest.ResponseRecorder{
			call(g.r, c.tok, http.MethodGet, c.path, ""),
			call(g.r, c.tok, http.MethodPost, "/api"+strings.TrimPrefix(path, "/ws"), body),
		} {
			if w.Code != c.want {
				t.Errorf("%s: %d %s, want %d", c.name, w.Code, w.Body, c.want)
			}
			if c.want == 403 && strings.Contains(w.Body.String(), "every project") {
				t.Errorf("%s: %s", c.name, w.Body)
			}
		}
	}
	// The MCP exec tool, through the hosted /mcp.
	httphandlers.SetRateLimiterDB(nil)
	for _, c := range []struct{ name, tok, want, env string }{
		{"project admin's token", tok("padmin", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), "no running pods", ""},
		{"editor's token", tok("editor", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), "requires the admin role", ""},
		{"staging token in production", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}), "API token's scope", ""},
		{"qa token in qa", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), "production's", "qa"},
	} {
		args := `{"project":"alpha","service":"web","env":"` + c.env + `","command":["ls"],"confirm":true}`
		if a := mcpCall(t, g.r, "/mcp", c.tok, "exec", args); !a.Result.IsError || !strings.Contains(a.text(), c.want) {
			t.Errorf("mcp %s: %q, want %q", c.name, a.text(), c.want)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}

// shellDefault gives a rig the instance config with no shell setting, which
// allows shell access.
func shellDefault(t *testing.T) func(*Deps) {
	t.Setenv("KUSO_SHELL_DISABLED", "")
	return func(d *Deps) { d.Config = config.New(nil, "kuso") }
}

// KUSO_SHELL_DISABLED refuses every route that runs a process in a pod.
func TestShellKillSwitch(t *testing.T) {
	t.Setenv("KUSO_SHELL_DISABLED", "true")
	g, _ := personRigWith(t, func(d *Deps) { d.Config = config.New(nil, "kuso") })
	padmin := g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}})
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/ws/projects/alpha/services/web/terminal", ""},
		{http.MethodGet, "/ws/projects/alpha/services/web/exec", ""},
		{http.MethodPost, "/api/projects/alpha/services/web/exec", `{"command":["ls"]}`},
		{http.MethodPost, "/api/projects/alpha/sandboxes/s1/exec", `{"command":["ls"]}`},
	} {
		w := call(g.r, padmin, c.method, c.path, c.body)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "KUSO_SHELL_DISABLED") {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	httphandlers.SetRateLimiterDB(nil)
	if a := mcpCall(t, g.r, "/mcp", padmin, "exec", `{"project":"alpha","service":"web","command":["ls"],"confirm":true}`); !a.Result.IsError || !strings.Contains(a.text(), "KUSO_SHELL_DISABLED") {
		t.Errorf("mcp exec: %q", a.text())
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}
