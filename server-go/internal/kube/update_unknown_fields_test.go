package kube

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// A downgraded server (or the auto-revert after a failed leader gate)
// must not delete spec fields a newer release wrote that this binary has
// no struct field for.
func TestUpdate_PreservesUnknownSpecFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := fakeClient(t, seed(GVREnvironments, "KusoEnvironment", "kuso", "p-api-production",
		map[string]any{
			"project":     "p",
			"service":     "p-api",
			"futureField": map[string]any{"enabled": true},
			"placement":   map[string]any{"nodes": []any{"n1"}, "futureKey": "keep"},
		}))

	check := func(step string) {
		t.Helper()
		raw, err := c.Dynamic.Resource(GVREnvironments).Namespace("kuso").Get(ctx, "p-api-production", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if v, _, _ := unstructured.NestedBool(raw.Object, "spec", "futureField", "enabled"); !v {
			t.Fatalf("%s: spec.futureField dropped: %v", step, raw.Object["spec"])
		}
		if v, _, _ := unstructured.NestedString(raw.Object, "spec", "placement", "futureKey"); v != "keep" {
			t.Fatalf("%s: spec.placement.futureKey dropped: %v", step, raw.Object["spec"])
		}
	}

	if _, err := c.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "p-api-production",
		func(e *KusoEnvironment) error { e.Spec.Branch = "dev"; return nil }); err != nil {
		t.Fatal(err)
	}
	check("updateWithRetry")

	// A known field the caller clears must stay cleared.
	out, err := c.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "p-api-production",
		func(e *KusoEnvironment) error { e.Spec.Branch = "main"; e.Spec.Placement = nil; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if out.Spec.Branch != "main" || out.Spec.Placement != nil {
		t.Fatalf("update lost the caller's change: branch=%q placement=%v", out.Spec.Branch, out.Spec.Placement)
	}
	raw, _ := c.Dynamic.Resource(GVREnvironments).Namespace("kuso").Get(ctx, "p-api-production", metav1.GetOptions{})
	if v, _, _ := unstructured.NestedBool(raw.Object, "spec", "futureField", "enabled"); !v {
		t.Fatalf("update dropped spec.futureField: %v", raw.Object["spec"])
	}
}

// Unknown fields inside list elements survive too, paired by identity key,
// and an element the caller removed stays removed.
func TestUpdate_PreservesUnknownFieldsInListItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	c := fakeClient(t, seed(GVREnvironments, "KusoEnvironment", "kuso", "p-api-production",
		map[string]any{
			"project": "p",
			"service": "p-api",
			"volumes": []any{
				map[string]any{"name": "data", "mountPath": "/d", "futureVolField": "v"},
				map[string]any{"name": "cache", "mountPath": "/c", "futureVolField": "c"},
			},
			"envVars": []any{
				map[string]any{"name": "A", "value": "1", "futureEnvField": "a"},
				map[string]any{"name": "B", "value": "2", "futureEnvField": "b"},
			},
		}))

	if _, err := c.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "p-api-production",
		func(e *KusoEnvironment) error {
			e.Spec.Branch = "dev"
			e.Spec.Volumes = e.Spec.Volumes[1:]
			e.Spec.EnvVars[0], e.Spec.EnvVars[1] = e.Spec.EnvVars[1], e.Spec.EnvVars[0]
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	raw, err := c.Dynamic.Resource(GVREnvironments).Namespace("kuso").Get(ctx, "p-api-production", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	vols, _, _ := unstructured.NestedSlice(raw.Object, "spec", "volumes")
	if len(vols) != 1 || vols[0].(map[string]any)["name"] != "cache" || vols[0].(map[string]any)["futureVolField"] != "c" {
		t.Fatalf("volumes: want only cache with its futureVolField, got %v", vols)
	}
	envs, _, _ := unstructured.NestedSlice(raw.Object, "spec", "envVars")
	if len(envs) != 2 {
		t.Fatalf("envVars: %v", envs)
	}
	for _, e := range envs {
		m := e.(map[string]any)
		want := map[string]string{"A": "a", "B": "b"}[m["name"].(string)]
		if m["futureEnvField"] != want {
			t.Fatalf("envVars: %v lost or got the wrong futureEnvField: %v", m["name"], envs)
		}
	}
}

func TestMergeUnknownList_IndexPairingOnlyWhenLengthKept(t *testing.T) {
	t.Parallel()
	live := []any{map[string]any{"a": "1", "x": "keep1"}, map[string]any{"a": "2", "x": "keep2"}}
	typed := []any{map[string]any{"a": "1"}, map[string]any{"a": "2"}}

	same := []any{map[string]any{"a": "1"}, map[string]any{"a": "3"}}
	mergeUnknownList(live, typed, same)
	if same[0].(map[string]any)["x"] != "keep1" || same[1].(map[string]any)["x"] != "keep2" {
		t.Fatalf("same length: unknown keys not kept by index: %v", same)
	}

	shorter := []any{map[string]any{"a": "2"}}
	mergeUnknownList(live, typed, shorter)
	if _, ok := shorter[0].(map[string]any)["x"]; ok {
		t.Fatalf("changed length without an identity key must not pair by index: %v", shorter)
	}
}
