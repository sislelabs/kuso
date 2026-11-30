package handlers_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/envisolation"
	httpsrv "kuso/server/internal/http"
	"kuso/server/internal/kube"
)

func TestSettings_NetworkBlockNodeIPs(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "Setting" WHERE key = $1`, envisolation.NodeIPBlockSetting); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.ExecContext(ctx, `DELETE FROM "Setting" WHERE key = $1`, envisolation.NodeIPBlockSetting)
	})
	cs := fake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{
		Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "5.75.1.2"}}}})
	iss, _ := auth.NewIssuer("test-secret", time.Hour)
	r := httpsrv.NewRouter(httpsrv.Deps{DB: d, Issuer: iss, Logger: slog.Default(), Kube: &kube.Client{Clientset: cs}, Namespace: "kuso"})
	seedAdminUser(t, d)
	tok := loginAndGetToken(t, r)
	do := func(method, body string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, "/api/admin/settings/network", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rr := httptest.NewRecorder()
		r.ServeHTTP(rr, req)
		var out map[string]any
		_ = json.NewDecoder(rr.Body).Decode(&out)
		return rr.Code, out
	}

	if code, got := do(http.MethodGet, ""); code != 200 || got["blockNodeIPs"] != false || got["exposed"] != true || got["hairpinSafe"] != false {
		t.Fatalf("default: %d %v", code, got)
	}
	// No Traefik LoadBalancer publishing the node IP: apps may reach their
	// own domains only through it, so switching on needs force.
	if code, _ := do(http.MethodPut, `{"blockNodeIPs":true}`); code != http.StatusConflict {
		t.Fatalf("unsafe enable: %d, want 409", code)
	}
	if code, _ := do(http.MethodPut, `{}`); code != http.StatusBadRequest {
		t.Fatalf("empty body: %d, want 400", code)
	}
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"}, Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
		Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{IP: "5.75.1.2"}}}}}
	if _, err := cs.CoreV1().Services("traefik").Create(ctx, svc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if code, got := do(http.MethodPut, `{"blockNodeIPs":true}`); code != 200 || got["blockNodeIPs"] != true || got["source"] != "setting" || got["exposed"] != false {
		t.Fatalf("enable: %d %v", code, got)
	}
	if code, got := do(http.MethodPut, `{"blockNodeIPs":false}`); code != 200 || got["blockNodeIPs"] != false || got["source"] != "setting" {
		t.Fatalf("disable: %d %v", code, got)
	}
}
