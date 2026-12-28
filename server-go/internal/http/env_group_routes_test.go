package http

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// envAddressings are the ways the dashboard, the CLI and MCP name one env:
// the whole-project copy web-staging (whose only env CR is
// alpha-web-staging-production, labelled staging) by its base service or by
// itself, a preview, and a one-service named env.
var envAddressings = []struct{ service, env string }{
	{"web", "staging"},
	{"web-staging", "staging"},
	{"web-staging", "production"},
	{"web", "preview-pr-7"},
	{"web", "qa"},
}

// Every route that takes (service, env) must reach the same env CR however
// it is addressed. A 404 about the environment, or "no running pods" (the
// shell's form of it), means the handler composed a CR name of its own
// instead of going through kube.ResolveServiceEnv / ServiceEnvTarget.
//
// Without KUSO_TEST_PG_DSN the DB is empty and a handler that reads it first
// fails with a 500 before resolving anything, so run it with a DB.
func TestEveryServiceEnvRouteResolvesEnvGroups(t *testing.T) {
	d, user := &db.DB{}, "root"
	if dsn := os.Getenv("KUSO_TEST_PG_DSN"); dsn != "" {
		var err error
		if d, err = db.Open(dsn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.Close() })
		if _, err := d.ExecContext(t.Context(), `TRUNCATE "User" CASCADE`); err != nil {
			t.Fatal(err)
		}
		d.EvictAllTenancy()
		user = "owner"
		if _, err := d.ExecContext(t.Context(), `INSERT INTO "User" (id, username, email, password, "isActive", provider, "createdAt", "updatedAt")
			VALUES ('owner', 'owner', 'owner@example.com', 'h', true, 'local', NOW(), NOW())`); err != nil {
			t.Fatal(err)
		}
		if err := d.SetUserInstanceRole(t.Context(), "owner", db.InstanceRoleAdmin); err != nil {
			t.Fatal(err)
		}
	}
	routes := walkRoutes(t, newEnvScopeRig(t).r)
	checked := 0
	for _, rt := range routes {
		if !strings.Contains(rt.pattern, "/services/{service}") {
			continue
		}
		// A build's, cron's, run's or volume backup's own name already
		// pins the service.
		if strings.Contains(rt.pattern, "/builds/{build}/cancel") || strings.Contains(rt.pattern, "retry-release") ||
			strings.Contains(rt.pattern, "{volume}") || strings.Contains(rt.pattern, "/crons/") {
			continue
		}
		for _, a := range envAddressings {
			g := newEnvScopeRigDB(t, d)
			seedPreviewAndPods(t, g)
			tok, err := g.iss.Sign(auth.Claims{UserID: user, Username: user, Permissions: []string{"settings:admin"}})
			if err != nil {
				t.Fatal(err)
			}
			vars := map[string]string{"project": "alpha", "service": a.service, "env": a.env, "build": "b-staging", "name": "FOO", "host": "x.example.com"}
			path := fill(rt.pattern, vars)
			if !strings.Contains(rt.pattern, "{env}") {
				path += "?env=" + url.QueryEscape(a.env)
			}
			body := `{"env":"` + a.env + `","environment":"` + a.env + `","host":"x.example.com","key":"FOO","value":"x","command":["true"],"tag":"v2"}`
			w := call(g.r, tok, rt.method, path, body)
			msg := w.Body.String()
			if w.Code == http.StatusForbidden || w.Code == http.StatusUnauthorized {
				t.Fatalf("%s: the admin was refused (%d %s); the test proves nothing", rt, w.Code, msg)
			}
			// The rig has no var FOO, host or secret to delete, and b-staging
			// is web-staging's build.
			missingItem := strings.Contains(msg, `env var \"FOO\"`) || strings.Contains(msg, `domain \"x.example.com\"`) ||
				strings.Contains(msg, `"secret not found"`) || strings.Contains(msg, "build b-staging not found") || strings.Contains(msg, "no error x1 is recorded")
			if (w.Code == http.StatusNotFound && !missingItem) || strings.Contains(msg, "no running pods") {
				t.Errorf("%s (%s, %s): %d %s", rt, a.service, a.env, w.Code, strings.TrimSpace(msg))
			}
			checked++
		}
	}
	if checked < 300 {
		t.Fatalf("only %d requests checked; the route filter is wrong", checked)
	}
}

// seedPreviewAndPods adds web's preview pr-7 and one running pod to every
// env CR of the rig.
func seedPreviewAndPods(t *testing.T, g *envScopeRig) {
	t.Helper()
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "preview", Branch: "feat",
		Image: &kube.KusoImage{Repository: "r/alpha/web", Tag: "t"}}}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(e)
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVREnvironments.GroupVersion().WithKind("KusoEnvironment"))
	u.SetName("alpha-web-pr-7")
	u.SetNamespace("kuso")
	u.SetLabels(map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web", kube.LabelEnv: "preview-pr-7"})
	if err := g.dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	for _, cr := range []string{"alpha-web-production", "alpha-web-qa", "alpha-web-staging-production", "alpha-web-pr-7"} {
		p := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: cr + "-abc", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": cr}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true}}},
		}
		if _, err := g.cs.CoreV1().Pods("kuso").Create(t.Context(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	g.dyn.ClearActions()
	g.cs.ClearActions()
}
