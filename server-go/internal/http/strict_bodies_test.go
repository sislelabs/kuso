package http

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"kuso/server/internal/auth"
)

// A misspelled field is a 400 naming it, never a success that changed
// nothing, and a run names one environment.
func TestUnknownBodyFieldIsRefused(t *testing.T) {
	t.Parallel()
	g := newEnvScopeRig(t)
	tok, err := g.iss.Sign(auth.Claims{UserID: "root", Permissions: []string{"settings:admin"}})
	if err != nil {
		t.Fatal(err)
	}
	const svc = "/api/projects/alpha/services/web"
	for _, c := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"PATCH", svc, `{"prot":8080}`, 400, `unknown field "prot"`},
		{"PATCH", svc + "/envs/qa/overrides", `{"set":{"resources":{"limits":{"cpu":"1"}},"replicas":2}}`, 400, "replicas"},
		{"PUT", svc + "/envs/qa/maintenance", `{"enable":true}`, 400, `unknown field "enable"`},
		{"POST", svc + "/runs", `{"command":["true"],"environment":"qa"}`, 400, "/envs/qa/runs"},
		{"POST", svc + "/envs/qa/runs", `{"command":["true"],"environment":"production"}`, 400, "not the one in the URL (qa)"},
		{"POST", svc + "/envs/qa/runs", `{"command":["true"],"environment":"alpha-web-qa","allowProductionData":true}`, 200, ""},
		// What shipped clients send beyond what the handler uses.
		{"POST", svc + "/envs/qa/domains", `{"host":"qa.example.com","tls":true}`, 201, ""},
		{"POST", svc + "/envs/qa/domains", `{"host":"qa2.example.com","tls":false}`, 400, "always served over HTTPS"},
		{"POST", svc + "/env", `{"envVars":[{"name":"A","value":"1","source":"managed-secret","addon":"db","envValue":"2","envRef":"db.URL","envOnly":true,"noServiceValue":true,"plain":false}],"allowPending":true}`, 204, ""},
		{"POST", "/api/projects/alpha/services", `{"name":"pasted","runtime":"dockerfile","repo":{"url":"https://github.com/o/r"},"envValues":[{"name":"PASTED","value":"1","line":3}],"skipFirstBuild":true}`, 201, "PASTED"},
		{"POST", "/api/projects/alpha/services", `{"name":"typo","envValues":[{"name":"A","vaule":"1"}]}`, 400, `unknown field "vaule"`},
	} {
		w := call(g.r, tok, c.method, c.path, c.body)
		if w.Code != c.code || !strings.Contains(strings.ReplaceAll(w.Body.String(), `\"`, `"`), c.want) {
			t.Errorf("%s %s %s = %d %s; want %d %s", c.method, c.path, c.body, w.Code, w.Body, c.code, c.want)
		}
	}
}

// Handlers read their own request bodies with decodeStrict.
func TestHandlersDecodeBodiesStrictly(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("handlers/*.go")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	lenient := regexp.MustCompile(`json\.NewDecoder\([^\n]*r\.Body`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := lenient.Find(b); m != nil {
			t.Errorf("%s: %s ignores unknown fields; use decodeStrict", f, m)
		}
	}
}
