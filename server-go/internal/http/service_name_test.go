package http

import (
	"net/http"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The CLI names services by CR name ("alpha-api"). A var set that way must
// reach the env the service runs as, not an unmounted "alpha-alpha-api-…".
func TestCRNamedServiceRouteReachesTheEnv(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	if _, w := g.do(g.session(t, "padmin", nil), "PUT", "/api/projects/alpha/services/alpha-api/env-vars/PROBE", `{"value":"x"}`); w.Code != http.StatusOK {
		t.Fatalf("PUT: %d %s", w.Code, w.Body)
	}
	env := g.env(t, "alpha-api-production")
	reached := false
	for _, v := range env.Spec.EnvVars {
		reached = reached || v.Name == "PROBE"
	}
	for _, name := range env.Spec.EnvFromSecrets {
		if sec, err := g.cs.CoreV1().Secrets("kuso").Get(t.Context(), name, metav1.GetOptions{}); err == nil {
			_, ok := sec.Data["PROBE"]
			reached = reached || ok
		}
	}
	if !reached {
		t.Errorf("PROBE reached neither alpha-api-production's vars nor a Secret it mounts (%v)", env.Spec.EnvFromSecrets)
	}
}

func TestShortServicePath(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"/api/projects/shop/services/shop-web/env-vars/X": "/api/projects/shop/services/web/env-vars/X",
		"/api/projects/shop/services/web/env-vars/X":      "/api/projects/shop/services/web/env-vars/X",
		"/ws/projects/shop/services/shop-web/logs":        "/ws/projects/shop/services/web/logs",
		"/api/projects/shop/staged/shop-web":              "/api/projects/shop/staged/web",
		"/api/hooks/deploy/shop/shop-web":                 "/api/hooks/deploy/shop/web",
		"/api/projects/shop/addons/shop-db":               "/api/projects/shop/addons/shop-db",
		"/api/projects/shop/services":                     "/api/projects/shop/services",
		"/api/projects/shop-x/services/shop-web":          "/api/projects/shop-x/services/shop-web",
		// Its short form is the CR name of the service "web".
		"/api/projects/shop/services/shop-shop-web/env-vars/X": "",
	} {
		if got, _ := shortServicePath(in); got != want {
			t.Errorf("%s → %s, want %s", in, got, want)
		}
	}
}
