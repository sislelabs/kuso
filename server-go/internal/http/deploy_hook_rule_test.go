package http

import (
	"net/http"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// A deploy hook that reaches production is production's credential: an
// editor may see that it is on, not its URL.
func TestDeployHookURLFollowsProductionRule(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	for _, svc := range []string{"web", "web-staging"} {
		if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: builds.DeployHookSecretName("alpha", svc), Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: svc}},
			Data: map[string][]byte{"TOKEN": []byte("hook-" + svc)},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		who, svc string
		open     bool
		url      bool
	}{
		{"editor", "web", false, false},
		{"editor", "web", true, true},
		{"editor", "web-staging", false, true},
		{"padmin", "web", false, true},
		{"owner", "web", false, true},
	} {
		g.editorsMayEditProduction(c.open)
		w := call(g.r, g.session(t, c.who, nil), "GET", "/api/projects/alpha/services/"+c.svc+"/deploy-hook", "")
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `"enabled":true`) {
			t.Errorf("%s %s (open=%t): %d %s", c.who, c.svc, c.open, w.Code, body)
		}
		if got := strings.Contains(body, "hook-"+c.svc); got != c.url {
			t.Errorf("%s %s (open=%t): URL shown=%t, want %t: %s", c.who, c.svc, c.open, got, c.url, body)
		}
	}
}
