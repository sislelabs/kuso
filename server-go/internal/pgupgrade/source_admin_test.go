package pgupgrade

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// D-2: the copy reads an appRole source as its admin, or a FORCE ROW LEVEL
// SECURITY table makes pg_dump fail.
func TestBuildJob_ReadsSourceAsAdmin(t *testing.T) {
	t.Parallel()
	target := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "p-db-v17", Namespace: "kuso"}}
	env := buildJob(target, State{Source: "p-db", Job: "j"}, false).Spec.Template.Spec.Containers[0].Env
	for name, key := range map[string]string{"SRC_ADMIN_USER": "ADMIN_USER", "SRC_ADMIN_PASSWORD": "ADMIN_PASSWORD"} {
		var ref *corev1.SecretKeySelector
		for _, e := range env {
			if e.Name == name && e.ValueFrom != nil {
				ref = e.ValueFrom.SecretKeyRef
			}
		}
		if ref == nil || ref.Name != "p-db-admin" || ref.Key != key || ref.Optional == nil || !*ref.Optional {
			t.Errorf("%s = %+v, want optional p-db-admin/%s", name, ref, key)
		}
	}
}
