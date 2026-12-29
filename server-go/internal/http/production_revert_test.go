package http

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Taking an environment back to what it serves takes its service's settings
// back too. An editor may do that for production, not to production by way of
// another environment.
func TestEditorCannotRevertProductionThroughAnotherEnvironment(t *testing.T) {
	t.Parallel()
	for env, want := range map[string]int{"production": http.StatusOK, "qa": http.StatusForbidden} {
		t.Run(env, func(t *testing.T) {
			g, _ := personRig(t)
			padmin, editor := g.session(t, "padmin", nil), g.session(t, "editor", nil)
			patch := func(port string) {
				t.Helper()
				if w := call(g.r, padmin, "PATCH", "/api/projects/alpha/services/web", `{"port":`+port+`}`); w.Code >= 300 {
					t.Fatalf("%d %s", w.Code, w.Body)
				}
			}
			port := func() any {
				u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), "alpha-web", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				return u.Object["spec"].(map[string]any)["port"]
			}
			patch("8001")
			name := "alpha-web-" + env
			raw, err := json.Marshal(g.env(t, name).Spec)
			if err != nil {
				t.Fatal(err)
			}
			yes := true
			for rev, ready := range map[string]int32{"1": 1, "2": 0} {
				ann := map[string]string{kube.AnnRolloutConfig: base64.StdEncoding.EncodeToString(raw), "deployment.kubernetes.io/revision": rev}
				if _, err := g.cs.AppsV1().ReplicaSets("kuso").Create(t.Context(), &appsv1.ReplicaSet{
					ObjectMeta: metav1.ObjectMeta{Name: name + "-" + rev, Namespace: "kuso", Annotations: ann, CreationTimestamp: metav1.Now(),
						Labels:          map[string]string{"app.kubernetes.io/instance": name},
						OwnerReferences: []metav1.OwnerReference{{Kind: "Deployment", Name: name, UID: "d", Controller: &yes}}},
					Status: appsv1.ReplicaSetStatus{ReadyReplicas: ready},
				}, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.cs.AppsV1().Deployments("kuso").Create(t.Context(), &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso", UID: "d", Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}}}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			patch("8002")

			path := "/api/projects/alpha/services/web/envs/" + env + "/serving-revert"
			w := call(g.r, editor, "GET", path, "")
			var plan struct {
				Available bool
				Token     string
			}
			if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || !plan.Available {
				t.Fatalf("plan: %d %s", w.Code, w.Body)
			}
			w = call(g.r, editor, "POST", path, `{"token":"`+plan.Token+`"}`)
			if w.Code != want || want == http.StatusForbidden && !strings.Contains(w.Body.String(), "production_admin_required") {
				t.Errorf("%d %s, want %d", w.Code, w.Body, want)
			}
			wantPort := int64(8001)
			if want == http.StatusForbidden {
				wantPort = 8002
			}
			if got := port(); got != wantPort {
				t.Errorf("the service listens on %v, want %d", got, wantPort)
			}
		})
	}
}
