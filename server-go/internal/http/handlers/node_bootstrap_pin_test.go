package handlers

import (
	"context"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/nodejoin"
)

// Behind a proxy that terminates TLS the VM sees the proxy's key, so a pin
// on ours would refuse every join.
func TestJoinPin_OnlyWhenThePublicURLServesOurKey(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	own := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	handler := func(objs ...*corev1.Secret) *NodeBootstrapHandler {
		cs := kubefake.NewSimpleClientset()
		for _, o := range objs {
			if _, err := cs.CoreV1().Secrets("kuso").Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		return &NodeBootstrapHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.Default()}
	}
	h := handler(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kuso-server-tls", Namespace: "kuso"},
		Data:       map[string][]byte{corev1.TLSCertKey: own},
	})
	if got := h.joinPin(context.Background(), srv.URL); got == "" || got != nodejoin.CertKeyPin(own) {
		t.Errorf("pin = %q, want the served key", got)
	}
	plain := httptest.NewServer(http.NotFoundHandler())
	defer plain.Close()
	if got := h.joinPin(context.Background(), plain.URL); got != "" {
		t.Errorf("pin = %q for a URL that does not serve our key", got)
	}
	if got := handler().joinPin(context.Background(), srv.URL); got != "" {
		t.Errorf("pin = %q without a kuso-server-tls Secret", got)
	}
}
