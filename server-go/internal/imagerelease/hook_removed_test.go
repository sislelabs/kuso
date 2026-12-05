package imagerelease

import (
	"context"
	"log/slog"
	"testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// `service set --release-clear` while an image was held behind a failed
// hook left it held forever, and status kept saying the hook failed.
func TestReconcile_HookRemovedPromotesTheHeldImage(t *testing.T) {
	t.Parallel()
	pending := &kube.KusoImage{Repository: "ghcr.io/x/y", Tag: "v2"}
	kc := fakeKube(t, seedEnv("alpha-web-production", kube.KusoEnvironmentSpec{
		Project: "alpha", Service: "alpha-web", Kind: "production", PendingImage: pending,
	}))
	r := &countingRunner{outcome: releaserun.OutcomeFailed}
	var promoted []string
	w := &Watcher{Kube: kc, Namespace: "kuso", Logger: slog.Default(), Release: r,
		OnPromoted: func(_ context.Context, _ *kube.KusoEnvironment, img kube.KusoImage, _ string) error {
			promoted = append(promoted, img.Tag)
			return nil
		}}
	if err := w.reconcileOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	w.wait()
	env, err := kc.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if env.Spec.PendingImage != nil || env.Spec.Image == nil || env.Spec.Image.Tag != "v2" {
		t.Fatalf("image %+v pending %+v, want v2 promoted", env.Spec.Image, env.Spec.PendingImage)
	}
	if r.calls.Load() != 0 || len(promoted) != 1 {
		t.Fatalf("hook runs %d, promotions %v; want none and one", r.calls.Load(), promoted)
	}
}
