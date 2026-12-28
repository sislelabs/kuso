package http

import (
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// The MCP tools against this server's own answers, not a stub's.
func TestMCPDeletesAskAboutCopies(t *testing.T) {
	g, _, _ := binRig(t)
	markStagingCopyOfWeb(t, g)
	admin := g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}})
	for _, c := range []struct {
		name, tool, args string
		refused          bool
		want             []string
	}{
		{"service with a copy", "manage_service", `{"project":"alpha","service":"web","action":"delete","confirmName":"web","confirm":true}`,
			true, []string{"staging", "Nothing was deleted", "withEnvironments=true"}},
		{"the same with call_api", "call_api", `{"method":"DELETE","path":"/api/projects/alpha/services/web","confirm":true}`,
			true, []string{"staging", "withEnvironments=true"}},
		{"whole environment", "manage_environment", `{"project":"alpha","name":"staging","action":"delete","confirmName":"staging","confirm":true}`,
			true, []string{"web-staging", "wholeProject=true"}},
		{"group environment named by service", "manage_environment", `{"project":"alpha","service":"web","name":"staging","action":"delete","confirmName":"staging","confirm":true}`,
			true, []string{"delete the service web-staging"}},
		{"with the copies", "manage_service", `{"project":"alpha","service":"web","action":"delete","confirmName":"web","withEnvironments":true,"confirm":true}`,
			false, []string{"recycle bin"}},
	} {
		a := mcpCall(t, g.r, "/mcp", admin, c.tool, c.args)
		if a.Result.IsError != c.refused {
			t.Errorf("%s: error=%v: %s", c.name, a.Result.IsError, a.text())
		}
		for _, w := range c.want {
			if !strings.Contains(a.text(), w) {
				t.Errorf("%s: no %q in: %s", c.name, w, a.text())
			}
		}
		for _, name := range []string{"alpha-web", "alpha-web-staging"} {
			if got := g.cr(t, kube.GVRServices, name); !got.exists || (got.inBin == "") != c.refused {
				t.Errorf("%s: %s is %+v", c.name, name, got)
			}
		}
	}
}

func TestMCPApplyStartsTheFirstBuild(t *testing.T) {
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}})
	for _, c := range []struct{ svc, extra, want string }{
		{"fresh", "", "fresh: first build started"},
		{"later", `,"noBuild":true`, "No first build was started for later"},
	} {
		yaml := `project: alpha\nservices:\n  - name: ` + c.svc + `\n    runtime: dockerfile\n    port: 3000\n    repo: https://github.com/acme/a\n`
		a := mcpCall(t, g.r, "/mcp", admin, "apply", `{"project":"alpha","yaml":"`+yaml+`"`+c.extra+`}`)
		if a.Result.IsError || !strings.Contains(a.text(), c.want) {
			t.Errorf("%s: error=%v: %s", c.svc, a.Result.IsError, a.text())
		}
	}
}
