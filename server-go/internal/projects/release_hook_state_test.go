package projects

import (
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
)

// An image deploy whose release hook failed read "running (Live)": image
// deploys have no build record, so the build-based release_failed never
// fired, and only `rollout wait` read status.applyError.
func TestRollupState_ImageReleaseHookFailed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		ready  int32
		detail string
	}{
		{"old image serving", 1, "the release hook of r/web:v2 failed (exit code 3, attempt 1); the previous image keeps serving"},
		{"nothing serving", 0, "no replicas are ready"},
	} {
		e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production", Annotations: map[string]string{
			imagerelease.AnnFailedImage: "r/web:v2", imagerelease.AnnFailedAttempts: "1", imagerelease.AnnFailedReason: "exit code 3",
		}}}
		e.Spec.Image = &kube.KusoImage{Repository: "r/web", Tag: "v1"}
		e.Spec.PendingImage = &kube.KusoImage{Repository: "r/web", Tag: "v2"}
		e.Status = map[string]any{"replicas": map[string]any{"desired": int32(1), "ready": tc.ready, "updated": int32(1)}}
		(&Service{}).populateRollupState(t.Context(), "kuso", e, nil)
		if d, _ := e.Status["stateDetail"].(string); e.Status["state"] != stateReleaseFailed || !strings.Contains(d, tc.detail) {
			t.Errorf("%s: %v %q, want %s %q", tc.name, e.Status["state"], d, stateReleaseFailed, tc.detail)
		}
	}
}
