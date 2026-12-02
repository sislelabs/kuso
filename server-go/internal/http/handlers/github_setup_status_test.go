package handlers

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// An editor's service page says whether a push deploys it, which needs to
// know whether the GitHub App is set up: it got a 403 and said it couldn't
// tell (round-6 UX L8). The App's identity stays with admins.
func TestSetupStatus_TellsMembersOnlyWhetherItIsConfigured(t *testing.T) {
	t.Parallel()
	cs := kubefake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kuso-github-app", Namespace: "kuso"},
		Data: map[string][]byte{"GITHUB_APP_ID": []byte("42"), "GITHUB_APP_SLUG": []byte("kuso-x"),
			"GITHUB_APP_PRIVATE_KEY": []byte("k"), "GITHUB_APP_WEBHOOK_SECRET": []byte("w")},
	})
	h := &GithubConfigureHandler{Kube: &kube.Client{Clientset: cs}, Namespace: "kuso", Logger: slog.Default()}
	for _, tc := range []struct {
		perms []string
		slug  bool
	}{{[]string{string(auth.PermSettingsAdmin)}, true}, {nil, false}} {
		r := httptest.NewRequest(http.MethodGet, "/api/github/setup-status", nil)
		r = r.WithContext(auth.ContextWithClaims(r.Context(), &auth.Claims{UserID: "u", Permissions: tc.perms}))
		w := httptest.NewRecorder()
		h.SetupStatus(w, r)
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `"configured"`) || strings.Contains(body, "kuso-x") != tc.slug {
			t.Errorf("perms %v: %d %s", tc.perms, w.Code, body)
		}
	}
}
