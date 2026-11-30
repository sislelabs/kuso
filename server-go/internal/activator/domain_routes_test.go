package activator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// Two services share a host by path: each path wakes (and proxies to) its
// own env, with the prefix stripped here because Traefik only strips it on
// the direct route.
func TestServe_RoutesByPathAndStrips(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, false)
	f.ready.Store(true)
	f.setSpec(t, map[string]any{"domainRoutes": []any{map[string]any{"host": staleHost, "path": "/api", "stripPath": true}}})

	rec := f.do(http.MethodGet, "/api/users%2F1?q=1", nil)
	if rec.Code != 200 || rec.Body.String() != "page /users/1" {
		t.Errorf("stripped request: %d %q", rec.Code, rec.Body)
	}
	if rec := f.do(http.MethodGet, "/api", nil); rec.Body.String() != "page /" {
		t.Errorf("bare prefix: %q", rec.Body)
	}
	before := f.upstream.Load()
	for _, p := range []string{"/", "/apiary"} {
		if rec := f.do(http.MethodGet, p, nil); rec.Code != 404 {
			t.Errorf("%s outside the claimed path: %d, want 404", p, rec.Code)
		}
	}
	if f.upstream.Load() != before {
		t.Error("a request outside the claimed path reached the app")
	}

	// The same host's root belongs to another env with its own password
	// and maintenance state: neither leaks onto /api, and /api can't be
	// used to get around them.
	root := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoEnvironment",
		"metadata": map[string]any{"name": "alpha-root-production", "namespace": staleNS},
		"spec": map[string]any{"host": "root.example.com", "additionalHosts": []any{staleHost},
			"basicAuthSecret": "s", "basicAuthMarker": "ab"},
	}}
	if _, err := f.a.kc.Dynamic.Resource(kube.GVREnvironments).Namespace(staleNS).Create(context.Background(), root, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.setSpec(t, nil)
	if rec := f.do(http.MethodGet, "/", nil); rec.Code != 403 {
		t.Errorf("protected root without the marker: %d, want 403", rec.Code)
	}
	if rec := f.do(http.MethodGet, "/api/x", nil); rec.Code != 200 {
		t.Errorf("/api next to a protected root: %d, want 200", rec.Code)
	}
	f.setSpec(t, maintenanceOn("x"))
	if rec := f.do(http.MethodGet, "/api/x", nil); rec.Code != 503 {
		t.Errorf("/api in maintenance: %d, want 503", rec.Code)
	}
}

func TestStripPrefixKeepsEncodedPath(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/api/a%2Fb":   "/a%2Fb",
		"/api":         "/",
		"/%61pi/a%2Fb": "/a/b",
	} {
		r := httptest.NewRequest(http.MethodGet, "http://h"+in, nil)
		stripPrefix(r, "/api")
		if got := r.URL.EscapedPath(); got != want || r.Header.Get("X-Forwarded-Prefix") != "/api" {
			t.Errorf("%s → %q (%q), want %q", in, got, r.Header.Get("X-Forwarded-Prefix"), want)
		}
	}
}

// The informer transform must keep every field the index reads.
func TestSlimEnvKeepsDomainRoutes(t *testing.T) {
	t.Parallel()
	u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"domainRoutes": []any{map[string]any{"host": "h", "path": "/p"}}}}}
	out, err := slimEnvForHostIndex(u)
	if err != nil || !strings.Contains(strings.Join(keysOf(out.(*unstructured.Unstructured)), ","), "domainRoutes") {
		t.Fatalf("domainRoutes dropped (%v, %v)", out, err)
	}
}

func keysOf(u *unstructured.Unstructured) []string {
	var out []string
	for k := range u.Object["spec"].(map[string]any) {
		out = append(out, k)
	}
	return out
}
