package github

import (
	"context"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

func TestPreviewTakesItsBaseOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := e2eShapedService(nil)
	for k, v := range map[string]any{
		"command": []any{"prod-cmd"},
		"release": map[string]any{"command": []any{"prod-migrate"}},
		"envVars": []any{map[string]any{"name": "STRIPE_KEY", "value": "prod-live"}},
	} {
		if err := unstructured.SetNestedField(svc.obj.Object, v, "spec", k); err != nil {
			t.Fatal(err)
		}
	}
	base := e2eShapedBaseEnv()
	for k, v := range map[string]any{
		"command":      []any{"staging-cmd"},
		"release":      map[string]any{"command": []any{"staging-migrate"}},
		"resources":    map[string]any{"limits": map[string]any{"memory": "2Gi"}},
		"replicaCount": int64(3),
		"overrides": map[string]any{
			"fields":    []any{"resources", "command", "release", "scale"},
			"varsUnset": []any{"STRIPE_KEY", "SERVICE_ONLY"},
			"buildArgs": map[string]any{"MODE": "staging"},
		},
	} {
		if err := unstructured.SetNestedField(base.obj.Object, v, "spec", k); err != nil {
			t.Fatal(err)
		}
	}
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), svc, base)
	secs := d.Kube.Clientset.CoreV1().Secrets("kuso")
	if _, err := secs.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-secrets", Namespace: "kuso"}, Data: map[string][]byte{"SERVICE_ONLY": []byte("x"), "KEEP": []byte("1")}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		u, err := d.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, "alpha-api-pr-7", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var env kube.KusoEnvironment
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, &env); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(env.Spec.Command, []string{"staging-cmd"}) || env.Spec.Release == nil || !slices.Equal(env.Spec.Release.Command, []string{"staging-migrate"}) || env.Spec.Resources == nil {
			t.Errorf("%s: command %v, release %+v, resources %v; want the base's", when, env.Spec.Command, env.Spec.Release, env.Spec.Resources)
		}
		if env.Spec.ReplicaCountValue() != 1 || env.Spec.Overrides.HasField(projects.OverrideScale) {
			t.Errorf("%s: %d replicas, want the preview's own one", when, env.Spec.ReplicaCountValue())
		}
		if env.Spec.Overrides == nil || env.Spec.Overrides.BuildArgs["MODE"] != "staging" {
			t.Errorf("%s: overrides = %+v, want the base's build args", when, env.Spec.Overrides)
		}
		for _, v := range env.Spec.EnvVars {
			if v.Name == "STRIPE_KEY" {
				t.Errorf("%s: the preview has STRIPE_KEY, which its base unsets", when)
			}
		}
		for _, n := range env.Spec.EnvFromSecrets {
			if sec, err := secs.Get(ctx, n, metav1.GetOptions{}); err == nil && sec.Data["SERVICE_ONLY"] != nil {
				t.Errorf("%s: %s gives the preview SERVICE_ONLY, which its base unsets", when, n)
			}
		}
	}
	dispatchPR7(t, d)
	check("after the PR opened")
	if _, err := projects.New(d.Kube, "kuso").SetEnvVar(ctx, "alpha", "api", "OTHER", projects.SetEnvVarRequest{Value: "x"}); err != nil {
		t.Fatal(err)
	}
	check("after a change of the service")
	dispatchPR7(t, d)
	check("after another push")
}
