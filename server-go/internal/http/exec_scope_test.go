package http

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	httphandlers "kuso/server/internal/http/handlers"
)

// kuso exec and kuso cp take the same tokens a run does. Past every check
// the rig has no pods, so the handler answers 503.
func TestExecScopedTokens(t *testing.T) {
	g, _ := personRig(t)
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
	const args = `{"project":"alpha","service":"web","command":["ls"],"confirm":true}`
	for _, c := range []struct{ name, tok, want string }{
		{"project admin's token", tok("padmin", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), "no running pods"},
		{"editor's token", tok("editor", auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}), "requires the admin role"},
		{"staging token in production", tok("member", auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}), "API token's scope"},
	} {
		if a := mcpCall(t, g.r, "/mcp", c.tok, "exec", args); !a.Result.IsError || !strings.Contains(a.text(), c.want) {
			t.Errorf("mcp %s: %q, want %q", c.name, a.text(), c.want)
		}
	}
	if wr := g.writes(); len(wr) > 0 {
		t.Errorf("changed the cluster: %v", wr)
	}
}
