package http

import (
	"context"
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// After `env share web JWT`, a service value named JWT wins over the shared
// one in the pod. env set used to do that silently (exit 0, no warning)
// while secret set refused; every service-value write now refuses it the
// same way unless forced.
func TestServiceValueRefusesToShadowASharedKey(t *testing.T) {
	t.Parallel()
	rig := func() (*envScopeRig, string) {
		g := newEnvScopeRig(t)
		ctx := context.Background()
		u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(ctx, "alpha-web", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := unstructured.SetNestedStringSlice(u.Object, []string{"JWT"}, "spec", "sharedEnvKeys"); err != nil {
			t.Fatal(err)
		}
		if _, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
		tok, err := g.iss.Sign(auth.Claims{UserID: "root", Permissions: []string{"settings:admin"}})
		if err != nil {
			t.Fatal(err)
		}
		return g, tok
	}
	const svc = "/api/projects/alpha/services/web"
	for _, c := range []struct{ method, path, body string }{
		{"PUT", svc + "/env-vars/JWT", `{"value":"x","auto":true}`},
		{"PUT", svc + "/env-vars/JWT", `{"value":"x"}`},
		{"PUT", svc + "/env-vars/JWT", `{"secretValue":"x"}`},
		{"POST", svc + "/changes", `{"envSet":[{"name":"JWT","value":"x"}]}`},
	} {
		g, tok := rig()
		w := call(g.r, tok, c.method, c.path, c.body)
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"shadowed"`) || !strings.Contains(w.Body.String(), "env unshare") {
			t.Errorf("%s %s %s: %d %s, want a 409 that explains", c.method, c.path, c.body, w.Code, w.Body)
		}
		forced := strings.Replace(c.body, "{", `{"force":true,`, 1)
		if w := call(g.r, tok, c.method, c.path, forced); w.Code == http.StatusConflict {
			t.Errorf("%s %s %s: %d %s, want force to go through", c.method, c.path, forced, w.Code, w.Body)
		}
	}
	// A name the service doesn't take from a shared secret is not refused.
	g, tok := rig()
	if w := call(g.r, tok, "PUT", svc+"/env-vars/OTHER", `{"value":"x","auto":true}`); w.Code == http.StatusConflict {
		t.Errorf("OTHER: %d %s", w.Code, w.Body)
	}
}
