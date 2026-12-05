package projects

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A deleted env held by a finalizer read "unknown" while it hung.
func TestRollupState_Deleting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		age    time.Duration
		detail string
	}{
		{"just deleted", time.Minute, "being deleted"},
		{"held", 12 * time.Minute, "deletion blocked by finalizer example.com/hold for 12m0s"},
	} {
		when := metav1.NewTime(time.Now().Add(-tc.age))
		e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "fin-production", DeletionTimestamp: &when, Finalizers: []string{"example.com/hold"}}}
		e.Spec.Image = &kube.KusoImage{Repository: "r", Tag: "t"}
		(&Service{}).populateRollupState(t.Context(), "kuso", e, nil)
		if e.Status["state"] != stateDeleting || e.Status["stateDetail"] != tc.detail {
			t.Errorf("%s: %v %q, want %s %q", tc.name, e.Status["state"], e.Status["stateDetail"], stateDeleting, tc.detail)
		}
	}
}
