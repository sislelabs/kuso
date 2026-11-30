package activator

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

// setSpec edits the fixture env's spec and drops the host index so the
// next request sees it.
func (f *staleFixture) setSpec(t *testing.T, fields map[string]any) {
	t.Helper()
	envs := f.a.kc.Dynamic.Resource(kube.GVREnvironments).Namespace(staleNS)
	u, err := envs.Get(context.Background(), staleEnv, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range fields {
		if err := unstructured.SetNestedField(u.Object, v, "spec", k); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := envs.Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	f.a.hosts.idxMu.Lock()
	f.a.hosts.idx = nil
	f.a.hosts.idxMu.Unlock()
}

func maintenanceOn(message string) map[string]any {
	return map[string]any{"maintenance": map[string]any{"enabled": true, "message": message, "retryAfterSeconds": int64(120)}}
}

// Maintenance beats an awake app, a stored stale page, a wake and a
// WebSocket upgrade; stopped beats maintenance.
func TestServe_MaintenancePrecedence(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, true)
	f.ready.Store(true)
	if rec := f.do(http.MethodGet, "/", nil); rec.Code != 200 {
		t.Fatalf("before: %d", rec.Code)
	}

	f.setSpec(t, maintenanceOn("<b>db move</b>"))
	if rec := f.do(http.MethodGet, "/", nil); rec.Code != 503 {
		t.Fatalf("awake app answered %d during maintenance", rec.Code)
	}
	f.sleep()
	f.patches.Store(0)
	rec := f.do(http.MethodGet, "/", map[string]string{"Accept": "text/html"})
	if rec.Code != 503 || rec.Header().Get("X-Kuso-Stale") != "" {
		t.Fatalf("asleep: code %d stale %q, want a plain 503", rec.Code, rec.Header().Get("X-Kuso-Stale"))
	}
	if rec.Header().Get("Retry-After") != "120" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers = %v", rec.Header())
	}
	if b := rec.Body.String(); strings.Contains(b, "<b>db move") || !strings.Contains(b, "&lt;b&gt;db move") {
		t.Errorf("message not escaped in page")
	}
	if rec := f.do(http.MethodGet, "/ws", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}); rec.Code != 503 {
		t.Errorf("websocket upgrade: %d, want 503", rec.Code)
	}
	rec = f.do(http.MethodPost, "/api", map[string]string{"Accept": "application/json"})
	if rec.Code != 503 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") ||
		!strings.Contains(rec.Body.String(), `"error":"maintenance"`) || !strings.Contains(rec.Body.String(), `"retryAfterSeconds":120`) {
		t.Errorf("json client got %d %s", rec.Code, rec.Body)
	}
	if n := f.patches.Load(); n != 0 {
		t.Errorf("maintenance woke the env (%d scale patches)", n)
	}

	f.setSpec(t, map[string]any{"stopped": true})
	if rec := f.do(http.MethodGet, "/", nil); !strings.Contains(rec.Body.String(), "stopped") {
		t.Errorf("stopped env answered %q", rec.Body)
	}

	f.setSpec(t, map[string]any{"stopped": false, "maintenance": map[string]any{"enabled": false, "message": "x"}})
	f.ready.Store(true)
	if rec := f.do(http.MethodGet, "/", nil); rec.Code != 200 {
		t.Errorf("after: %d, want 200", rec.Code)
	}
}

func TestServe_MaintenanceDefaults(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, false)
	f.setSpec(t, map[string]any{"maintenance": map[string]any{"enabled": true}})
	rec := f.do(http.MethodGet, "/", nil)
	if rec.Code != 503 || rec.Header().Get("Retry-After") != "300" || !strings.Contains(rec.Body.String(), defaultMaintenanceMessage) {
		t.Fatalf("got %d %v %q", rec.Code, rec.Header(), rec.Body)
	}
}

// The catch-all route hands this process any host whose own router
// Traefik dropped, so a protected env is served only to a request the
// basicAuth middleware marked: not woken, not proxied, not replayed.
func TestServe_PasswordProtectedNeedsTheMiddlewareMark(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, true)
	f.ready.Store(true)
	f.do(http.MethodGet, "/", nil) // stored for serve-stale
	const marker = "00ff00ff00ff00ff00ff00ff00ff00ff"
	f.setSpec(t, map[string]any{"basicAuthSecret": staleEnv + "-ingress-auth", "basicAuthMarker": marker})

	var upstream http.Header
	base := f.a.proxyTransport
	f.a.proxyTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		upstream = r.Header.Clone()
		return base.RoundTrip(r)
	})

	for name, h := range map[string]map[string]string{
		"bare":         nil,
		"credentials":  {"Authorization": "Basic dmlzaXRvcjpwdw=="},
		"wrong marker": {kube.IngressAuthHeader(strings.Repeat("a", 32)): "visitor"},
		"empty header": {kube.IngressAuthHeader(marker): ""},
		"websocket":    {"Connection": "Upgrade", "Upgrade": "websocket"},
	} {
		if rec := f.do(http.MethodGet, "/", h); rec.Code != 403 || upstream != nil {
			t.Errorf("%s: code %d, reached app %v", name, rec.Code, upstream != nil)
		}
	}
	f.sleep()
	f.patches.Store(0)
	if rec := f.do(http.MethodGet, "/", nil); rec.Code != 403 || rec.Header().Get("X-Kuso-Stale") != "" {
		t.Errorf("asleep: code %d stale %q", rec.Code, rec.Header().Get("X-Kuso-Stale"))
	}
	if n := f.patches.Load(); n != 0 {
		t.Errorf("unauthenticated request woke the env (%d)", n)
	}

	f.ready.Store(true)
	rec := f.do(http.MethodPost, "/", map[string]string{kube.IngressAuthHeader(marker): "visitor"})
	if rec.Code != 200 {
		t.Fatalf("marked request: %d", rec.Code)
	}
	if upstream.Get(kube.IngressAuthHeader(marker)) != "" {
		t.Error("the marker reached the app")
	}
}

// Without a marker nothing can tell an authenticated request from one that
// came in through the catch-all route, so none is let through. The header
// an empty marker would name is guessable and opens nothing.
func TestServe_PasswordWithoutMarkerIsRefused(t *testing.T) {
	t.Parallel()
	f := newStaleFixture(t, true)
	f.ready.Store(true)
	f.setSpec(t, map[string]any{"basicAuthSecret": "team-preview-auth"})
	for name, h := range map[string]map[string]string{
		"bare":         nil,
		"credentials":  {"Authorization": "Basic dmlzaXRvcjpwdw=="},
		"empty marker": {kube.IngressAuthHeader(""): "visitor"},
	} {
		if rec := f.do(http.MethodGet, "/", h); rec.Code != 403 {
			t.Errorf("%s: code %d", name, rec.Code)
		}
	}
}

// A field missing from the slim copy would silently turn the feature off
// on every install with the env watch.
func TestSlimEnvKeepsAccessFields(t *testing.T) {
	t.Parallel()
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoEnvironment",
		"metadata": map[string]any{"name": "e", "namespace": "kuso"},
		"spec": map[string]any{
			"host": "h.example.com", "basicAuthSecret": "e-ingress-auth", "basicAuthMarker": "ab",
			"maintenance": map[string]any{"enabled": true, "message": "m"},
		},
	}}
	o, err := slimEnvForHostIndex(u)
	if err != nil {
		t.Fatal(err)
	}
	var e kube.KusoEnvironment
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.(*unstructured.Unstructured).Object, &e); err != nil {
		t.Fatal(err)
	}
	tgt, _ := buildHostIndex([]kube.KusoEnvironment{e}, time.Now()).lookup("h.example.com", "/")
	if tgt.maintenance == nil || tgt.maintenance.Message != "m" || tgt.authHeader != "X-Kuso-Access-ab" {
		t.Fatalf("target = %+v", tgt)
	}
}
