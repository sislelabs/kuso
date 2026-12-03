package addons

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// An addon in the recycle bin is stopped. Left mounted, every run of its
// services sat out the wait-for-addons budget on a host that was gone. The
// bin unmounts it, and a restore puts it back exactly where it was, also
// on an env that mounts everything, where a plain refresh would refuse it
// for colliding with the other postgres.
func TestBinnedAddonIsUnmountedAndRestoredInPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	addon := func(name string, age time.Duration) seed {
		return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{
				Name: "shop-" + name, Namespace: "kuso",
				Labels:            map[string]string{kube.LabelProject: "shop"},
				CreationTimestamp: metav1.NewTime(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).Add(age)),
			},
			Spec: kube.KusoAddonSpec{Project: "shop", Kind: "postgres"},
		})
	}
	api := []string{"shop-db-conn", "shop-api-secrets", "shop-api-production-secrets"}
	box := []string{"shop-db-conn", "shop-pg2-conn", "shop-box-secrets", "shop-box-production-secrets"}
	web := []string{"shop-web-secrets", "shop-web-production-secrets"}
	envs := map[string][]string{"shop-api-production": api, "shop-box-production": box, "shop-web-production": web}
	s := fakeService(t,
		seedProj("shop"),
		addon("db", 0), addon("pg2", time.Hour),
		seedEnvWithSecrets("shop", "api", "production", "shop-api-production", []string{"db"}, slices.Clone(api)),
		// No subscription list: mounts every addon.
		seedEnvWithSecrets("shop", "box", "production", "shop-box-production", nil, slices.Clone(box)),
		seedEnvWithSecrets("shop", "web", "production", "shop-web-production", []string{}, slices.Clone(web)),
	)
	for name := range envs {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		e.Spec.SharedEnvKeys = []string{}
		if _, err := putEnvFixture(ctx, s.Kube, "kuso", e); err != nil {
			t.Fatal(err)
		}
	}
	setBin := func(id any) {
		t.Helper()
		patch, _ := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{kube.AnnInBin: id}}})
		if _, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Patch(ctx, "shop-db", types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	envFrom := func(name string) []string {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.EnvFromSecrets
	}

	setBin("item-1")
	if err := s.DetachBinned(ctx, "shop", "shop-db"); err != nil {
		t.Fatalf("DetachBinned: %v", err)
	}
	for name, before := range envs {
		want := slices.DeleteFunc(slices.Clone(before), func(n string) bool { return n == "shop-db-conn" })
		if got := envFrom(name); !slices.Equal(got, want) {
			t.Errorf("in the bin, %s mounts %v, want %v", name, got, want)
		}
	}
	// A refresh from any other addon event keeps it unmounted.
	if err := s.RefreshEnvSecrets(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := envFrom("shop-api-production"); slices.Contains(got, "shop-db-conn") {
		t.Errorf("a refresh mounted the binned addon again: %v", got)
	}
	if conns, _ := s.ConnSecretsForProject(ctx, "shop"); slices.Contains(conns, "shop-db-conn") {
		t.Errorf("a new env would start with the binned addon: %v", conns)
	}

	setBin(nil)
	if err := s.RemountRestored(ctx, "shop", "shop-db"); err != nil {
		t.Fatalf("RemountRestored: %v", err)
	}
	for name, before := range envs {
		if got := envFrom(name); !slices.Equal(got, before) {
			t.Errorf("restored, %s mounts %v, want %v as before the bin", name, got, before)
		}
	}
	a, err := s.Kube.GetKusoAddon(ctx, "kuso", "shop-db")
	if err != nil {
		t.Fatal(err)
	}
	if a.Annotations[annBinMounts] != "" {
		t.Errorf("the record outlived the restore: %q", a.Annotations[annBinMounts])
	}
}

// Stopped with its project, an addon keeps its mounts: a refresh while the
// project is in the bin must not strip them, or the project comes back
// without its databases.
func TestAddonBinnedWithItsProjectStaysMounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	before := []string{"shop-db-conn", "shop-api-secrets", "shop-api-production-secrets"}
	s := fakeService(t,
		seedProj("shop"),
		typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-db", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop"},
				Annotations: map[string]string{kube.AnnInBin: "project-item"}},
			Spec: kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Stopped: true},
		}),
		seedEnvWithSecrets("shop", "api", "production", "shop-api-production", []string{"db"}, slices.Clone(before)),
	)
	e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "shop-api-production")
	e.Spec.SharedEnvKeys = []string{}
	if _, err := putEnvFixture(ctx, s.Kube, "kuso", e); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshEnvSecrets(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if e, _ = s.Kube.GetKusoEnvironment(ctx, "kuso", "shop-api-production"); !slices.Equal(e.Spec.EnvFromSecrets, before) {
		t.Errorf("envFromSecrets = %v, want %v", e.Spec.EnvFromSecrets, before)
	}
}
