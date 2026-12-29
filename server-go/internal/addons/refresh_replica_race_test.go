package addons

import (
	"context"
	"errors"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// CON-5: another replica adds an addon and rewrites the env between this
// refresh's list and its write. The retry must see the new addon.
func TestRefreshEnvSecrets_SeesAddonAddedOnAnotherReplica(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	addon := func(name, kind string) seed {
		return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-" + name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
			Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: kind},
		})
	}
	s := fakeService(t, seedProj("alpha"), addon("pg", "postgres"),
		seedEnvWithSecrets("alpha", "web", "production", "alpha-web-production", nil, []string{"alpha-pg-conn"}))
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	raced := false
	dyn.PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if raced {
			return false, nil, nil
		}
		raced = true
		if err := dyn.Tracker().Create(kube.GVRAddons, addon("cache", "redis").obj, "kuso"); err != nil {
			t.Error(err)
		}
		return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "kusoenvironments"}, "alpha-web-production", errors.New("stale"))
	})
	if err := s.RefreshEnvSecrets(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if !raced || !slices.Contains(env.Spec.EnvFromSecrets, "alpha-cache-conn") {
		t.Errorf("raced=%v envFrom=%v, want alpha-cache-conn", raced, env.Spec.EnvFromSecrets)
	}
}
