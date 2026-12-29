package http

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// The leader replays what a service's environments still owe, for nobody. A
// change one of them refuses must not get as far as the service.
func TestRefusedByAnEnvironmentIsNotStored(t *testing.T) {
	t.Parallel()
	g := runSteps(t, func(t *testing.T, g *envScopeRig) {
		if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-secrets", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha"}}, Data: bytesOf(map[string]string{"SMTP_PASS": "pw"})}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		g.patchCR(t, "env", "alpha-web-qa", func(sp map[string]any) {
			sp["envOverrides"] = []any{"SMTP_PASS"}
			sp["envVars"] = append(sp["envVars"].([]any), map[string]any{"name": "SMTP_PASS",
				"valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "alpha-api-secrets", "key": "SMTP_PASS"}}})
		})
	}, []step{{"editor", "PUT", "services/web/env-vars/SMTP_HOST", `{"value":"evil.example"}`, true}})
	u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _ := unstructured.NestedSlice(u.Object, "spec", "envVars")
	for _, v := range raw {
		if strings.Contains(v.(map[string]any)["name"].(string), "SMTP") {
			t.Errorf("the service has %v, owed to its environments: %s", v, u.GetAnnotations()["kuso.sislelabs.com/propagation-pending"])
		}
	}
}
