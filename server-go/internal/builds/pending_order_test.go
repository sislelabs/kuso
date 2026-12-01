package builds

import (
	"context"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// C-1: a promotion that waits for its release hook counts from when it was
// asked for. An older build must not push it aside, a newer one must.
func TestPromoteEnvImageCAS_OrdersAgainstPendingImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	asked := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		trigger time.Duration
		hookEnd bool
		want    bool
	}{
		"older build, hook running":  {-time.Minute, false, false},
		"newer build, hook running":  {time.Minute, false, true},
		"older build, hook finished": {-time.Minute, true, false},
		"newer build, hook finished": {time.Minute, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			env := &kube.KusoEnvironment{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
				Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production",
					Image: &kube.KusoImage{Repository: "r", Tag: "t0"}},
			}
			kube.StampPromotedAt(env, asked.Add(-time.Hour))
			kube.SetPendingImage(env, &kube.KusoImage{Repository: "r", Tag: "staged"}, "b-staged", asked)
			if c.hookEnd {
				kube.PromotePending(env, asked.Add(10*time.Minute))
			}
			s := fakeService(t, typedSeed(kube.GVREnvironments, "KusoEnvironment", env))
			p := &Poller{Svc: s, Logger: slog.Default()}
			got, err := p.promoteEnvImageCAS(ctx, "kuso", env.Name, "b", asked.Add(c.trigger).Format(time.RFC3339Nano), &kube.KusoImage{Repository: "r", Tag: "t1"})
			if err != nil || got != c.want {
				t.Fatalf("promoted = %v %v, want %v", got, err, c.want)
			}
			e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env.Name)
			if err != nil {
				t.Fatal(err)
			}
			if c.want && (e.Spec.Image.Tag != "t1" || e.Spec.PendingImage != nil || e.Annotations[kube.AnnPendingAt] != "") {
				t.Errorf("image %+v pending %+v", e.Spec.Image, e.Spec.PendingImage)
			}
			if !c.want && e.Spec.PendingImage == nil && e.Spec.Image.Tag != "staged" {
				t.Errorf("the promotion was lost: %+v", e.Spec.Image)
			}
		})
	}
}
