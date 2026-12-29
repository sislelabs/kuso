package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func overridesFixture(t *testing.T, staging kube.KusoEnvironmentSpec) *Service {
	t.Helper()
	staging.Kind = "custom"
	return fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, SharedEnvKeys: []string{},
			Scale: &kube.KusoScaleSpec{Min: intp(2), Max: 2}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", staging),
		seedEnvSpec("alpha", "web", "preview-pr-3", "alpha-web-pr-3", kube.KusoEnvironmentSpec{Kind: "preview", PullRequest: &kube.KusoPullRequest{Number: 3}}),
	)
}

func overrideField(t *testing.T, o *EnvOverrides, g string) EnvOverrideField {
	t.Helper()
	for _, f := range o.Fields {
		if f.Field == g {
			return f
		}
	}
	t.Fatalf("no field %s in %+v", g, o.Fields)
	return EnvOverrideField{}
}

func TestPatchEnvOverrides_SetSurvivesPropagation(t *testing.T) {
	t.Parallel()
	s := overridesFixture(t, kube.KusoEnvironmentSpec{})
	ctx := context.Background()
	out, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{
		Set: map[string]json.RawMessage{"replicaCount": json.RawMessage("3")}})
	if err != nil {
		t.Fatal(err)
	}
	f := overrideField(t, out, OverrideScale)
	if f.Origin != OriginEnv || f.ServiceValue["replicaCount"] == nil {
		t.Errorf("scale = %+v, want own value with production's beside it", f)
	}
	if overrideField(t, out, OverridePort).Origin != OriginService {
		t.Error("port should still follow production")
	}
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, changedFields{Scale: true}); err != nil {
		t.Fatal(err)
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if e.Spec.ReplicaCountValue() != 3 {
		t.Errorf("replicas after propagation = %d, want 3", e.Spec.ReplicaCountValue())
	}
}

func TestPatchEnvOverrides_ResetTakesTheServiceValue(t *testing.T) {
	t.Parallel()
	s := overridesFixture(t, kube.KusoEnvironmentSpec{ReplicaCount: intp(1),
		Overrides: &kube.KusoEnvOverrides{Fields: []string{OverrideScale}}})
	ctx := context.Background()
	if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{Reset: []string{OverrideScale}}); err != nil {
		t.Fatal(err)
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if e.Spec.Overrides != nil || e.Spec.ReplicaCountValue() != 2 {
		t.Errorf("after reset: overrides %+v, replicas %d; want none and 2", e.Spec.Overrides, e.Spec.ReplicaCountValue())
	}
}

func TestPatchEnvOverrides_RefusesProductionPreviewsAndUnknownFields(t *testing.T) {
	t.Parallel()
	s := overridesFixture(t, kube.KusoEnvironmentSpec{})
	ctx := context.Background()
	pin := PatchEnvOverridesRequest{Pin: []string{OverrideScale}}
	if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "production", pin); !errors.Is(err, ErrInvalid) {
		t.Errorf("production: %v, want ErrInvalid", err)
	}
	if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "preview-pr-3", pin); !errors.Is(err, ErrConflict) {
		t.Errorf("preview: %v, want ErrConflict", err)
	}
	for name, req := range map[string]PatchEnvOverridesRequest{
		"unknown group":  {Pin: []string{"everything"}},
		"identity field": {Set: map[string]json.RawMessage{"project": json.RawMessage(`"beta"`)}},
		"pin-only field": {Set: map[string]json.RawMessage{"placement": json.RawMessage(`{}`)}},
		"keep and reset": {Pin: []string{OverrideScale}, Reset: []string{OverrideScale}},
		"bad port":       {Set: map[string]json.RawMessage{"port": json.RawMessage("70000")}},
		"negative scale": {Set: map[string]json.RawMessage{"replicaCount": json.RawMessage("-1")}},
	} {
		if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if e.Spec.Overrides != nil {
		t.Errorf("a refused patch wrote %+v", e.Spec.Overrides)
	}
}

// The reply describes the write even when reads still serve the env as it
// was before it, as a lagging informer does.
func TestPatchEnvOverrides_ReplyIsTheWrittenEnv(t *testing.T) {
	t.Parallel()
	s := overridesFixture(t, kube.KusoEnvironmentSpec{})
	ctx := context.Background()
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	before, err := dyn.Resource(kube.GVREnvironments).Namespace("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	written := false
	dyn.PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		written = true
		return false, nil, nil
	})
	dyn.PrependReactor("list", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return written, before.DeepCopy(), nil
	})
	out, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{
		Set: map[string]json.RawMessage{"port": json.RawMessage("9999")}})
	if err != nil {
		t.Fatal(err)
	}
	f := overrideField(t, out, OverridePort)
	if f.Origin != OriginEnv || fmt.Sprint(f.Value["port"]) != "9999" {
		t.Errorf("port = %+v, want this env's own 9999", f)
	}
}

// An override follows the rules a service edit follows: a value the service
// refuses would only fail later, in the environment's Helm release.
func TestPatchEnvOverrides_RefusesWhatAServiceRefuses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		env  kube.KusoEnvironmentSpec
		req  string
		want error
	}{
		"health check path":         {req: `{"set":{"healthcheck":{"path":"healthz"}}}`, want: ErrInvalid},
		"health check period":       {req: `{"set":{"healthcheck":{"path":"/healthz","periodSeconds":-5}}}`, want: ErrInvalid},
		"autoscaling min over max":  {req: `{"set":{"autoscaling":{"enabled":true,"minReplicas":9,"maxReplicas":2}}}`, want: ErrInvalid},
		"min over the default max":  {req: `{"set":{"autoscaling":{"enabled":true,"minReplicas":9}}}`, want: ErrInvalid},
		"autoscaling CPU target":    {req: `{"set":{"autoscaling":{"enabled":true,"maxReplicas":2,"targetCPUUtilizationPercentage":3000}}}`, want: ErrInvalid},
		"fast scale-up, no limit":   {req: `{"set":{"autoscaling":{"enabled":true,"maxReplicas":4,"scaleUpPods":3}}}`, want: ErrInvalid},
		"replicas on one disk":      {env: kube.KusoEnvironmentSpec{Volumes: []kube.KusoVolume{{Name: "data", MountPath: "/data"}}}, req: `{"set":{"replicaCount":3}}`, want: ErrInvalid},
		"sleep with fixed replicas": {env: kube.KusoEnvironmentSpec{ReplicaCount: intp(2)}, req: `{"set":{"sleep":{"enabled":true}}}`, want: ErrInvalid},
		"unset name":                {req: `{"varsUnset":["A\\nprune: true"]}`, want: ErrInvalid},
		"build arg name":            {req: `{"buildArgs":{"bad-name":"x"}}`, want: ErrInvalid},
		"valid values": {req: `{"set":{"healthcheck":{"path":"/healthz","periodSeconds":5},` +
			`"autoscaling":{"enabled":true,"minReplicas":2,"maxReplicas":4}},"buildArgs":{"GOOD_NAME":"x"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			var req PatchEnvOverridesRequest
			if err := json.Unmarshal([]byte(tc.req), &req); err != nil {
				t.Fatal(err)
			}
			if _, err := overridesFixture(t, tc.env).PatchEnvOverrides(ctx, "alpha", "web", "staging", req); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
}
