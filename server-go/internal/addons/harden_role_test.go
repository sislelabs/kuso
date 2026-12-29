package addons

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// An archive from before the conversion holds a data directory whose
// superuser is still kuso; a restore that expects postgres can't sign in.
func TestRestoredAppRole_FollowsTheTarget(t *testing.T) {
	t.Parallel()
	a := &kube.KusoAddon{Spec: kube.KusoAddonSpec{AppRole: true}}
	const before, since, after = "2026-12-28T00:00:00.000000Z", "2026-12-29T00:00:00.000000Z", "2026-12-30T00:00:00.000000Z"
	if !restoredAppRole(a, before) {
		t.Error("an addon created with the plain role has had it all along")
	}
	metav1.SetMetaDataAnnotation(&a.ObjectMeta, AnnAppRoleSince, since)
	if restoredAppRole(a, before) || !restoredAppRole(a, since) || !restoredAppRole(a, after) {
		t.Error("the restored roles must be those of the target time")
	}
}
