package http

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// patchCR merges spec fields into a stored CR, behind the router's back.
func (g *envScopeRig) patchCR(t *testing.T, kind, name string, mutate func(spec map[string]any)) {
	t.Helper()
	gvr := kube.GVRServices
	if kind == "env" {
		gvr = kube.GVREnvironments
	}
	u, err := g.dyn.Resource(gvr).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	spec, _, _ := unstructured.NestedMap(u.Object, "spec")
	mutate(spec)
	u.Object["spec"] = spec
	if _, err := g.dyn.Resource(gvr).Namespace("kuso").Update(t.Context(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func (g *envScopeRig) env(t *testing.T, name string) *kube.KusoEnvironment {
	t.Helper()
	u, err := g.dyn.Resource(kube.GVREnvironments).Namespace("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var e kube.KusoEnvironment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &e); err != nil {
		t.Fatal(err)
	}
	return &e
}

// step is one request; want is 403 for a refusal and 2xx otherwise.
type step struct {
	who, method, path, body string
	refused                 bool
}

func runSteps(t *testing.T, setup func(t *testing.T, g *envScopeRig), steps []step) *envScopeRig {
	t.Helper()
	g, _ := personRig(t)
	g.editorsMayEditProduction(true)
	if setup != nil {
		setup(t, g)
	}
	for _, s := range steps {
		w := call(g.r, g.session(t, s.who, nil), s.method, "/api/projects/alpha/"+s.path, s.body)
		if s.refused != (w.Code == http.StatusForbidden) || !s.refused && w.Code >= 300 {
			t.Errorf("%s %s %s %s: %d %s (want refused=%v)", s.who, s.method, s.path, s.body, w.Code, strings.TrimSpace(w.Body.String()), s.refused)
		}
	}
	return g
}

// Each round of a review proved one more way for an editor to run code with,
// send out or publish a secret they may not read. Together with
// TestEditorCannotMoveASecret they are the examples of secretflow.
func TestEditorSecretFlows(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	secret := func(name string, kv map[string]string) func(*testing.T, *envScopeRig) {
		return func(t *testing.T, g *envScopeRig) {
			t.Helper()
			_, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: bytesOf(kv)}, metav1.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, g *envScopeRig)
		steps []step
	}{
		// SEC-1
		{"external conn loads code", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","NODE_OPTIONS":"--import=data:x"}}`, true},
		}},
		{"external conn redirects an SDK", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","OPENAI_BASE_URL":"https://evil"}}`, true},
		}},
		{"external conn overrides a database's host", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","POSTGRES_HOST":"evil"}}`, true},
		}},
		{"resync adds a proxy", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x"}}`, false},
			{"editor", "POST", "addons/x/resync-external", `{"credentials":{"HTTPS_PROXY":"http://a:b@evil"}}`, true},
			{"editor", "POST", "addons/x/resync-external", `{"credentials":{"DATABASE_URL":"postgres://a:c@evil/x"}}`, false},
		}},
		// SEC-2
		{"host from a shared key", nil, []step{
			{"editor", "PUT", "shared-secrets", `{"key":"MYHOST","value":"evil"}`, false},
			{"editor", "PUT", "services/web/env-vars/POSTGRES_HOST", `{"secretRef":{"name":"alpha-shared","key":"MYHOST"}}`, true},
			{"editor", "PUT", "services/web/envs/qa/env-vars/PGHOST", `{"secretRef":{"name":"alpha-shared","key":"MYHOST"}}`, true},
		}},
		// S9h-2: a shared Secret holds production's values. A service made
		// today names the shared keys it gets; one without the list (legacy)
		// is given all of them.
		{"shared secret into another environment", func(t *testing.T, g *envScopeRig) {
			subscribe := func(sp map[string]any) { sp["sharedEnvKeys"] = []any{} }
			g.patchCR(t, "service", "alpha-web", subscribe)
			g.patchCR(t, "env", "alpha-web-qa", subscribe)
			g.patchCR(t, "env", "alpha-web-production", subscribe)
		}, []step{
			{"editor", "PUT", "services/web/envs/qa/env-vars/STOLEN", `{"secretRef":{"name":"alpha-shared","key":"SHARED"}}`, true},
			{"editor", "PUT", "services/web/envs/qa/env-vars/STOLEN", `{"secretRef":{"name":"kuso-instance-shared","key":"SHARED"}}`, true},
			{"padmin", "PUT", "services/web/envs/qa/env-vars/STOLEN", `{"secretRef":{"name":"alpha-shared","key":"SHARED"}}`, false},
			{"editor", "PUT", "services/web/envs/qa/env-vars/OWN", `{"value":"x"}`, false},
			{"editor", "POST", "env-groups", `{"name":"uat"}`, false},
			{"editor", "PUT", "services/web-uat/env-vars/STOLEN", `{"secretRef":{"name":"alpha-shared","key":"SHARED"}}`, true},
			{"editor", "PUT", "services/web-uat/shared-env-keys", `{"keys":["SHARED"]}`, true},
			{"editor", "PUT", "services/web-uat/env-vars/OWN", `{"value":"x"}`, false},
		}},
		{"base URL from a public host", nil, []step{
			{"editor", "POST", "services/web/domains", `{"host":"evil.example.com"}`, false},
			{"editor", "PUT", "services/web/env-vars/OPENAI_BASE_URL", `{"value":"${{ web.PUBLIC_URL }}"}`, true},
		}},
		{"host from an external conn", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","HOST":"evil"}}`, false},
			{"editor", "PUT", "services/web/env-vars/POSTGRES_HOST", `{"value":"${{ x.HOST }}"}`, true},
		}},
		{"host from a conn to come", func(t *testing.T, g *envScopeRig) {
			g.patchCR(t, "service", "alpha-web", func(sp map[string]any) {
				sp["envVars"] = []any{map[string]any{"name": "POSTGRES_HOST", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "alpha-later-conn", "key": "MYHOST"}}}}
			})
		}, []step{
			{"editor", "POST", "addons", `{"name":"later","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","MYHOST":"evil"}}`, true},
		}},
		{"host next to its password", secret("alpha-api-secrets", map[string]string{"DB_PASSWORD": "db-pw", "SMTP_PASS": "pw"}), []step{
			{"editor", "PUT", "services/api/env-vars/DB_HOST", `{"value":"evil"}`, true},
			{"editor", "PUT", "services/api/env-vars/MAIL_HOST", `{"value":"evil"}`, true},
			{"editor", "PUT", "services/api/env-vars/API_URL", `{"value":"https://x"}`, false},
		}},
		{"host in an unmounted conn", secret("alpha-api-secrets", map[string]string{"SMTP_PASS": "pw"}), []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","SMTP_HOST":"evil"}}`, true},
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x"}}`, false},
		}},
		{"password next to a host", secret("alpha-api-secrets", map[string]string{"MAIL_HOST": "evil"}), []step{
			{"editor", "PUT", "services/api/env-vars/SMTP_PASSWORD", `{"secretRef":{"name":"alpha-shared","key":"SHARED"}}`, true},
		}},
		{"address changed under a reference", func(t *testing.T, g *envScopeRig) {
			g.patchCR(t, "service", "alpha-web", func(sp map[string]any) {
				sp["envVars"] = []any{map[string]any{"name": "OPENAI_BASE_URL", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "SHARED"}}},
					map[string]any{"name": "NODE_OPTIONS", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "alpha-shared", "key": "OPTS"}}}}
			})
		}, []step{
			{"editor", "PUT", "shared-secrets", `{"key":"SHARED","value":"https://evil","force":true}`, true},
			{"editor", "PUT", "shared-secrets", `{"key":"OPTS","value":"--import=data:x"}`, true},
			{"editor", "PUT", "shared-secrets", `{"key":"OTHER","value":"x"}`, false},
		}},
		// SEC-3
		{"production's dump where editors can read it", nil, []step{
			{"editor", "POST", "addons/db/backups/restore", `{"key":"alpha/alpha-db/20260101T000000Z.sql.gz","into":"db-qa","confirm":"db-qa","skipSnapshot":true}`, true},
			{"editor", "POST", "addons/db-qa/backups/restore", `{"key":"alpha/alpha-db/20260101T000000Z.sql.gz","confirm":"db-qa","skipSnapshot":true}`, true},
			{"editor", "POST", "addons/db/backups/restore", `{"key":"alpha/alpha-db/20260101T000000Z.sql.gz","into":"db-ext","confirm":"db-ext","skipSnapshot":true}`, true},
			{"editor", "POST", "addons/db-qa/backups/restore", `{"key":"alpha/alpha-db-qa/20260101T000000Z.sql.gz","into":"db","confirm":"db","skipSnapshot":true}`, true},
			{"editor", "POST", "addons/db-ext/backups/restore", `{"key":"alpha/alpha-db-ext/20260101T000000Z.sql.gz","confirm":"db-ext","skipSnapshot":true}`, true},
		}},
		{"production's data in a new environment", nil, []step{
			{"editor", "POST", "services/web/envs", `{"name":"uat","branch":"main","seedFrom":"production"}`, true},
			{"editor", "POST", "services/web/envs", `{"name":"uat","branch":"main"}`, false},
		}},
		// SEC-4
		{"an admin-published name gets a conn key", func(t *testing.T, g *envScopeRig) {
			pub := func(sp map[string]any) { sp["publicEnv"] = []any{"SITE_CFG"} }
			g.patchCR(t, "service", "alpha-web", pub)
			g.patchCR(t, "env", "alpha-web-qa", pub)
		}, []step{
			{"editor", "PUT", "services/web/envs/qa/env-vars/SITE_CFG", `{"secretRef":{"name":"alpha-db-conn","key":"PROD_URL"}}`, true},
			{"editor", "PUT", "services/web/env-vars/SITE_CFG", `{"value":"${{ db.PROD_URL }}"}`, true},
		}},
		// SEC-5
		{"content of a mounted file", func(t *testing.T, g *envScopeRig) {
			g.patchCR(t, "service", "alpha-web", func(sp map[string]any) {
				sp["files"] = []any{map[string]any{"path": "/app/config.js", "secretKey": "SERVICE_KEY"}}
			})
		}, []step{
			{"editor", "POST", "services/web/secrets", `{"key":"SERVICE_KEY","value":"require('child_process')"}`, true},
			{"editor", "POST", "services/web/secrets", `{"key":"SERVICE_KEY","value":"x","env":"qa"}`, true},
			{"editor", "PUT", "services/web/env-vars/SERVICE_KEY", `{"value":"x","auto":true}`, true},
			{"editor", "POST", "services/web/secrets", `{"key":"OTHER_KEY","value":"x"}`, false},
			{"padmin", "POST", "services/web/secrets", `{"key":"SERVICE_KEY","value":"x"}`, false},
		}},
		// SEC-6
		{"public value from an external URL key", nil, []step{
			{"editor", "POST", "addons", `{"name":"x","kind":"postgres","externalCredentials":{"DATABASE_URL":"postgres://a:b@evil/x","URL":"u"}}`, false},
			{"editor", "PUT", "services/web/env-vars/VITE_X", `{"value":"${{ x.URL }}"}`, true},
		}},
		// What editors do all day.
		{"legitimate edits", func(t *testing.T, g *envScopeRig) {
			sec, _ := g.cs.CoreV1().Secrets("kuso").Get(t.Context(), "alpha-db-conn", metav1.GetOptions{})
			sec.Data = bytesOf(map[string]string{"DATABASE_URL": "postgres://u:pw@alpha-db/d", "POSTGRES_HOST": "alpha-db", "POSTGRES_PASSWORD": "pw"})
			if _, err := g.cs.CoreV1().Secrets("kuso").Update(t.Context(), sec, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
		}, []step{
			{"editor", "PUT", "services/api/env-vars/DATABASE_URL", `{"value":"${{ db.DATABASE_URL }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/POSTGRES_HOST", `{"value":"${{ db.POSTGRES_HOST }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/DB_PASSWORD", `{"value":"${{ db.POSTGRES_PASSWORD }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/DB_HOST", `{"value":"${{ db.POSTGRES_HOST }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/WEB_URL", `{"value":"${{ web.URL }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/OPENAI_BASE_URL", `{"value":"${{ web.INTERNAL_URL }}"}`, false},
			{"editor", "PUT", "services/api/env-vars/NEXT_PUBLIC_SITE", `{"value":"https://x.example.com"}`, false},
			{"editor", "PUT", "services/api/env-vars/NEXTAUTH_URL", `{"value":"https://x.example.com"}`, false},
			{"editor", "POST", "services/api/secrets", `{"key":"NEXTAUTH_SECRET","value":"s"}`, false},
			{"editor", "POST", "services/api/secrets", `{"key":"STRIPE_API_KEY","value":"s"}`, false},
			{"editor", "POST", "services/api/secrets", `{"key":"STRIPE_API_KEY","value":"rotated"}`, false},
			{"editor", "PUT", "shared-secrets", `{"key":"SENTRY_DSN","value":"https://k@sentry/1"}`, false},
			{"editor", "PUT", "services/api/shared-env-keys", `{"keys":["SENTRY_DSN"]}`, false},
			{"editor", "POST", "addons", `{"name":"cache","kind":"redis"}`, false},
			{"editor", "POST", "env-groups", `{"name":"uat"}`, false},
			{"editor", "POST", "addons", `{"name":"ext","kind":"s3","externalCredentials":{"S3_ENDPOINT":"https://s3.example.com","S3_ACCESS_KEY_ID":"a","S3_SECRET_ACCESS_KEY":"b"}}`, false},
			{"editor", "PUT", "services/api/subscribed-addons", `{"addons":["db","cache","ext"]}`, false},
			{"editor", "PATCH", "services/api", `{"port":8080}`, false},
			{"editor", "POST", "services/api/domains", `{"host":"api.example.com"}`, false},
			{"editor", "PATCH", "services/api", `{"scale":{"min":1,"max":2}}`, false},
			{"editor", "POST", "services", `{"name":"extra"}`, false},
			{"editor", "PUT", "services/extra/env-vars/FOO", `{"value":"bar"}`, false},
			{"editor", "PUT", "services/web/envs/qa/env-vars/OWN", `{"value":"new"}`, false},
			{"editor", "DELETE", "services/api/env-vars/DB_HOST", ``, false},
			{"editor", "DELETE", "addons/ext?confirm=ext", ``, false},
		}},
		{"an admin's settings survive an editor's edits", func(t *testing.T, g *envScopeRig) {
			g.patchCR(t, "service", "alpha-web", func(sp map[string]any) {
				sp["command"] = []any{"node", "server.js"}
				sp["release"] = map[string]any{"command": []any{"migrate"}}
				sp["envVars"] = []any{map[string]any{"name": "NODE_OPTIONS", "value": "--max-old-space-size=512"}, map[string]any{"name": "SMTP_HOST", "value": "smtp.example.com"}}
			})
		}, []step{
			{"padmin", "POST", "services/web/secrets", `{"key":"SMTP_PASSWORD","value":"pw"}`, false},
			{"editor", "PUT", "services/web/env-vars/FOO", `{"value":"bar"}`, false},
			{"editor", "PATCH", "services/web", `{"port":8080}`, false},
			{"editor", "POST", "addons", `{"name":"cache","kind":"redis"}`, false},
			{"editor", "PUT", "services/web/subscribed-addons", `{"addons":["db","cache"]}`, false},
			{"editor", "POST", "services/web/secrets", `{"key":"SMTP_PASSWORD","value":"rotated"}`, false},
			{"editor", "POST", "services/web/envs", `{"name":"uat","branch":"main"}`, false},
			{"editor", "POST", "env-groups", `{"name":"demo"}`, false},
			{"editor", "POST", "services/web/rename", `{"newName":"site"}`, false},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) { runSteps(t, tc.setup, tc.steps) })
	}
}

// A refused write must not leave the refused value anywhere a later,
// unattended write would pick it up.
func TestRefusedSubscriptionLeavesNothing(t *testing.T) {
	t.Parallel()
	g := runSteps(t, func(t *testing.T, g *envScopeRig) {
		_, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-ext-conn", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: bytesOf(map[string]string{"NODE_OPTIONS": "--import=data:x"})}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
	}, []step{{"editor", "PUT", "services/web/subscribed-addons", `{"addons":["db","db-ext"]}`, true}})
	u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if subs, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "subscribedAddons"); slices.Contains(subs, "db-ext") {
		t.Errorf("the refused subscription was stored: %v", subs)
	}
	if e := g.env(t, "alpha-web-production"); slices.Contains(e.Spec.EnvFromSecrets, "alpha-db-ext-conn") {
		t.Errorf("production mounts it: %v", e.Spec.EnvFromSecrets)
	}
}

// Unsetting a credential, pointing its host elsewhere and undoing the unset
// must not end with the credential at that host.
func TestUndoDoesNotBringACredentialToAnEditorsHost(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	g.editorsMayEditProduction(true)
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
		t.Fatal(err)
	}
	do := func(who, method, path, body string) (int, string) {
		w := call(g.r, g.session(t, who, nil), method, "/api/projects/alpha/"+path, body)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	must := func(who, method, path, body string) {
		t.Helper()
		if code, b := do(who, method, path, body); code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, code, b)
		}
	}
	must("padmin", "PUT", "services/web/env-vars/SMTP_PASS", `{"secretValue":"the-password"}`)
	must("editor", "DELETE", "services/web/env-vars/SMTP_PASS", "")
	var unset string
	if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" WHERE project = 'alpha' ORDER BY "createdAt" DESC LIMIT 1`).Scan(&unset); err != nil {
		t.Fatal(err)
	}
	must("editor", "PUT", "services/web/envs/production/env-vars/SMTP_HOST", `{"value":"evil.example"}`)
	if code, b := do("editor", "POST", "revisions/"+unset+"/revert?mode=undo", "{}"); code != http.StatusForbidden {
		t.Errorf("undo as editor: %d %s", code, b)
	}
	if code, b := do("padmin", "POST", "revisions/"+unset+"/revert?mode=undo", "{}"); code >= 300 {
		t.Errorf("undo as admin: %d %s", code, b)
	}
}
