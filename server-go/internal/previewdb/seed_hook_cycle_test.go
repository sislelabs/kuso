package previewdb

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// A named env seeded from production with a release hook and no image yet:
// the post-seed migration waited for the image while keeping the clone's
// restore lock, and promotion waited for the release hook, which needs that
// lock. The env's own hook migrates the seeded DB on its first deploy, so the
// seed must not wait for it.
func TestMigrateAfterSeed_NamedEnvWithoutImageDoesNotHoldTheClone(t *testing.T) {
	t.Parallel()
	const clone = "shop-db-staging"
	env := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-web-staging", Namespace: "kuso", Labels: map[string]string{kube.LabelEnv: "staging"}},
		Spec: kube.KusoEnvironmentSpec{
			Kind:           "custom",
			EnvFromSecrets: []string{addons.ConnSecretName(clone)},
			Release:        &kube.KusoReleaseSpec{Command: []string{"sh", "-c", "migrate up"}},
		},
	}
	c := newFakeCloner(t, env)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holdCtx, release, ok := c.holdClone(ctx, "kuso", clone)
	if !ok {
		t.Fatal("holdClone refused")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.migrateAfterSeed(holdCtx, "kuso", "shop", "staging", clone, 1)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		cancel()
		<-done
		release()
		t.Fatal("post-seed migration waited for the env's image while holding the clone's restore lock")
	}
	release()

	jobs, err := c.Kube.Clientset.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs.Items) != 0 {
		t.Errorf("no migrate Job expected: the env's release hook migrates on first deploy; got %d", len(jobs.Items))
	}
	l, err := addonop.For(c.Kube).Lock(ctx, "kuso", clone, addonop.Migrate, addonop.StartTTL)
	if err != nil {
		t.Fatalf("release hook could not take the clone after the seed: %v", err)
	}
	l.Release(ctx)
}

func TestOwnHookMigratesSeed(t *testing.T) {
	t.Parallel()
	img := &kube.KusoImage{Repository: "r/app", Tag: "abc"}
	for _, tc := range []struct {
		kind string
		img  *kube.KusoImage
		want bool
	}{
		{"custom", nil, true},
		{"production", nil, true},
		{"custom", img, false},
		{"preview", nil, false},
		{"preview", img, false},
	} {
		e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Kind: tc.kind, Image: tc.img}}
		if got := ownHookMigratesSeed(e); got != tc.want {
			t.Errorf("kind %q image %v: got %v, want %v", tc.kind, tc.img != nil, got, tc.want)
		}
	}
}
