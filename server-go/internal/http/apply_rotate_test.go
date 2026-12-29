package http

import (
	"net/http"
	"strings"
	"testing"
)

func TestApply_DryRunNamesTheSecretsARotationReplaces(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	admin := g.session(t, "padmin", nil)
	const yml = "project: alpha\nservices:\n  - name: gen\n    runtime: image\n    image: {repository: nginx, tag: \"1\"}\n    port: 80\n    env:\n      SESSION_KEY: { generate: hex32 }\n"
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/apply", yml); w.Code != http.StatusOK {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	const named = `"secretsToRotate":[{"resource":"service:gen","fields":["SESSION_KEY"]}]`
	if got := call(g.r, admin, http.MethodPost, "/api/projects/alpha/apply?dryRun=1&rotateSecrets=1", yml).Body.String(); !strings.Contains(got, named) {
		t.Errorf("dry run of a rotation = %s", got)
	}
	if got := call(g.r, admin, http.MethodPost, "/api/projects/alpha/apply?dryRun=1", yml).Body.String(); strings.Contains(got, "SESSION_KEY") {
		t.Errorf("a plan without a rotation names the key: %s", got)
	}
}
