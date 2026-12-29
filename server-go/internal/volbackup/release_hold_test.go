package volbackup

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// C-9: a release decided on one hold leaves a hold taken since alone.
func TestHold_ReleaseKeepsANewerHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}
	r, _, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)}, svc, boundPVC(), deployment(), restoreJob(time.Now()))
	r.tick(ctx, false)
	stale := getEnv(t, r)
	if stale.Annotations[kube.AnnVolumeHold] == "" {
		t.Fatal("setup: no hold")
	}
	newer := `{"job":"another-restore"}`
	if _, err := r.Kube.UpdateKusoEnvironmentBookkeeping(ctx, "kuso", testEnv, func(e *kube.KusoEnvironment) error {
		e.Annotations[kube.AnnVolumeHold] = newer
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.release(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if e := getEnv(t, r); e.Annotations[kube.AnnVolumeHold] != newer || !e.Spec.Stopped {
		t.Errorf("stopped=%v hold=%q; the newer hold was dropped", e.Spec.Stopped, e.Annotations[kube.AnnVolumeHold])
	}
}
