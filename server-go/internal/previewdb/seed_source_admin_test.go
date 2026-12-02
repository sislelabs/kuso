package previewdb

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// D-2: an appRole source's conn role cannot dump a table it owns with FORCE
// ROW LEVEL SECURITY, so the seed reads the source as its admin when the
// source has one.
func TestBuildSeedJob_ReadsSourceAsAdmin(t *testing.T) {
	t.Parallel()
	env := buildSeedJob("kuso", "p", "p-db", "p-db-pr-1", "", 1).Spec.Template.Spec.Containers[0].Env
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
