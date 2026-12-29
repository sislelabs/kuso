package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// Who may do what with a sandbox, through the real router: editors (and
// people and tokens limited to environments) only outside production and
// never with production's data; project admins anywhere, production's data
// only when they ask for it. A refused request changes nothing.
func TestSandboxAccess(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	const base = "/api/projects/alpha/sandboxes"
	qa := &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}
	read := &auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}}
	for _, c := range []struct {
		who          string
		scope        *auth.TokenScope
		open         bool // editorsMayEditProduction
		method, path string
		body         string
		want         int
	}{
		{"viewer", nil, false, "GET", base, "", 200},
		{"viewer", nil, false, "GET", base + "/s-prod", "", 200},
		{"viewer", nil, false, "POST", base, `{"service":"web","env":"qa"}`, 403},
		{"viewer", nil, false, "POST", base + "/s-qa/exec", `{"command":["id"]}`, 403},
		{"viewer", nil, false, "DELETE", base + "/s-qa", "", 403},

		{"editor", nil, false, "POST", base, `{"service":"web","env":"qa"}`, 201},
		{"editor", nil, false, "POST", base, `{"env":"qa","image":"node:22"}`, 201},
		{"editor", nil, false, "POST", base, `{"service":"web"}`, 403},
		{"editor", nil, false, "POST", base, `{"service":"web","env":"production"}`, 403},
		{"editor", nil, false, "POST", base, `{"image":"node:22"}`, 403},
		{"editor", nil, false, "POST", base, `{"service":"web","env":"qa","allowProductionData":true}`, 403},
		{"editor", nil, true, "POST", base, `{"service":"web"}`, 403},
		{"editor", nil, true, "POST", base, `{"service":"web","env":"qa","allowProductionData":true}`, 403},
		{"editor", nil, false, "POST", base + "/s-qa/exec", `{"command":["id"]}`, 409}, // allowed; no pod in the fake
		{"editor", nil, false, "POST", base + "/s-prod/exec", `{"command":["id"]}`, 403},
		{"editor", nil, false, "POST", base + "/s-qa-data/exec", `{"command":["id"]}`, 403},
		{"editor", nil, true, "POST", base + "/s-prod/exec", `{"command":["id"]}`, 403},
		{"editor", nil, true, "POST", base + "/s-qa-data/exec", `{"command":["id"]}`, 403},
		{"editor", nil, false, "GET", base + "/s-prod/logs", "", 403},
		{"editor", nil, false, "POST", base + "/s-prod/extend", `{"ttl":"1h"}`, 403},
		{"editor", nil, false, "DELETE", base + "/s-prod", "", 403},
		{"editor", nil, false, "POST", base + "/s-qa/extend", `{"ttl":"1h"}`, 200},
		{"editor", nil, false, "DELETE", base + "/s-qa", "", 204},

		{"qaeditor", nil, false, "POST", base, `{"service":"web","env":"qa"}`, 201},
		{"qaeditor", nil, false, "POST", base, `{"service":"web-staging","env":"staging"}`, 403},
		{"qaeditor", nil, false, "GET", base, "", 403},
		{"qaeditor", nil, false, "GET", base + "?env=qa", "", 200},
		{"qaeditor", nil, false, "GET", base + "?env=production", "", 403},
		{"qaeditor", nil, false, "GET", base + "/s-prod", "", 403},

		{"padmin", qa, false, "POST", base, `{"service":"web","env":"qa"}`, 201},
		{"padmin", qa, false, "POST", base, `{"service":"web","env":"qa","allowProductionData":true}`, 403},
		{"padmin", qa, false, "POST", base + "/s-qa-data/exec", `{"command":["id"]}`, 403},
		{"padmin", qa, false, "POST", base + "/s-prod/exec", `{"command":["id"]}`, 403},
		{"padmin", read, false, "POST", base, `{"service":"web","env":"qa"}`, 403},
		{"padmin", read, false, "GET", base, "", 200},

		{"padmin", nil, false, "POST", base, `{"service":"web"}`, 201},
		{"padmin", nil, false, "POST", base, `{"service":"web","env":"qa","allowProductionData":true}`, 201},
		{"padmin", nil, false, "POST", base + "/s-prod/exec", `{"command":["id"]}`, 409},
		{"padmin", nil, false, "DELETE", base + "/s-qa-data", "", 204},
	} {
		g, _ := personRig(t)
		g.editorsMayEditProduction(c.open)
		g.writes()
		w := call(g.r, g.session(t, c.who, c.scope), c.method, c.path, c.body)
		if w.Code != c.want {
			t.Errorf("%s (%v, open=%t) %s %s %s: %d %s, want %d", c.who, c.scope, c.open, c.method, c.path, c.body, w.Code, w.Body, c.want)
		}
		if w.Code == http.StatusForbidden {
			if wr := g.writes(); len(wr) > 0 {
				t.Errorf("%s %s %s: refused but changed the cluster: %v", c.who, c.method, c.path, wr)
			}
		}
	}
}

func TestSandboxExecPathGetsTheLargerBodyCap(t *testing.T) {
	t.Parallel()
	for p, want := range map[string]bool{
		"/api/projects/alpha/sandboxes/s1/exec":     true,
		"/api/projects/alpha/sandboxes/s1/extend":   false,
		"/api/projects/alpha/services/web/exec":     false,
		"/api/projects/alpha/sandboxes/s1/exec/x":   false,
		"/api/projects/alpha/sandboxes/s1/exec?x=1": false,
	} {
		if got := isSandboxExecPath(p); got != want {
			t.Errorf("%s: %t", p, got)
		}
	}
}

// What an editor's sandbox in qa mounts: qa's own database and secret,
// none of production's. A project admin's token limited to qa gets no more:
// qa's values include what it inherits from production.
func TestEditorSandboxHoldsNoProductionData(t *testing.T) {
	t.Parallel()
	for _, who := range []struct {
		user  string
		scope *auth.TokenScope
	}{{"editor", nil}, {"padmin", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}}} {
		t.Run(who.user, func(t *testing.T) { sandboxHoldsNoProductionData(t, who.user, who.scope) })
	}
}

func sandboxHoldsNoProductionData(t *testing.T, user string, scope *auth.TokenScope) {
	g, _ := personRig(t)
	w := call(g.r, g.session(t, user, scope), "POST", "/api/projects/alpha/sandboxes", `{"service":"web","env":"qa"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var v struct {
		Name     string
		Secrets  []string
		Withheld []string
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(v.Secrets, []string{"alpha-db-qa-conn"}) {
		t.Errorf("mounted %v", v.Secrets)
	}
	for _, p := range []string{"alpha-db-conn", "alpha-web-secrets"} {
		if !slices.Contains(v.Withheld, p) {
			t.Errorf("%s not withheld: %v", p, v.Withheld)
		}
	}
	u, err := g.dyn.Resource(kube.GVRRuns).Namespace("kuso").Get(t.Context(), v.Name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec, _ := u.Object["spec"].(map[string]any)
	delete(spec, "sandbox") // the names of what was withheld
	raw, _ := json.Marshal(spec)
	for _, leak := range []string{"alpha-db-conn", "alpha-web-secrets", "alpha-shared", "prod-literal", "qa-literal"} {
		if strings.Contains(string(raw), leak) {
			t.Errorf("the sandbox spec holds %s: %s", leak, raw)
		}
	}
}
