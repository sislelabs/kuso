package secretflow

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

// ISO7-M1: a mount of a production addon's conn is a new reference too, not
// only a variable read from it.
func TestReadsProductionConnCountsNewMounts(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	for name, env := range map[string]string{"alpha-db-used": "qa", "alpha-db-qa": "qa"} {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"project": "alpha", "kind": "postgres"}}}
		u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
		u.SetName(name)
		u.SetNamespace("kuso")
		u.SetLabels(map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: env})
		if err := dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	g := &guard{kc: &kube.Client{Dynamic: dyn}}
	ctx := WithCaller(t.Context(), &Caller{ProductionAddons: func(context.Context, string) (map[string]bool, error) {
		return map[string]bool{"alpha-db-used": true}, nil
	}})
	env := func(mounts ...string) *unstructured.Unstructured {
		from := make([]any, len(mounts))
		for i, m := range mounts {
			from[i] = m
		}
		return &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"project": "alpha", "envFromSecrets": from, "subscribedAddons": []any{"db-used"}}}}
	}
	legacy := func(mounts ...string) *unstructured.Unstructured {
		u := env(mounts...)
		unstructured.RemoveNestedField(u.Object, "spec", "subscribedAddons")
		return u
	}
	for _, c := range []struct {
		name      string
		cur, next *unstructured.Unstructured
		want      bool
	}{
		{"mounts production's", env("alpha-web-secrets"), env("alpha-web-secrets", "alpha-db-used-conn"), true},
		{"mounts its own", env("alpha-web-secrets"), env("alpha-web-secrets", "alpha-db-qa-conn"), false},
		{"mounted it already", env("alpha-db-used-conn"), env("alpha-db-used-conn"), false},
		// Mount-all is the legacy service's policy, so a refresh re-adding
		// every conn grants nothing the env wasn't already given.
		{"legacy mount-all refresh", legacy("alpha-web-secrets"), legacy("alpha-web-secrets", "alpha-db-used-conn"), false},
		{"drops its list to mount production's", env("alpha-web-secrets"), legacy("alpha-web-secrets", "alpha-db-used-conn"), true},
	} {
		got, err := g.readsProductionConn(ctx, kube.GVREnvironments, "kuso", "alpha", c.cur, c.next)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
