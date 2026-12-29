package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// PatchService → propagateChangedToEnvs is the single highest-leverage
// chokepoint in this package: the kusoenvironment chart reads ONLY the
// env CR, so any service-level field that doesn't mirror onto every
// owned env CR never reaches a running pod. These tests pin the
// load-bearing invariants the propagate.go comments flag as "keeps
// breaking in refactors" — exercised end-to-end through the public
// PatchService method against a fake apiserver.

// envByName lists the owned envs for (project, service) and returns
// them keyed by CR name, so assertions read the post-propagation
// state straight from the apiserver (not the in-memory svc copy).
func envByName(t *testing.T, s *Service, project, service string) map[string]kube.KusoEnvironment {
	t.Helper()
	envs, err := s.Kube.ListKusoEnvironmentsByLabels(context.Background(), "kuso", map[string]string{
		labelProject: project,
		labelService: service,
	})
	if err != nil {
		t.Fatalf("list envs: %v", err)
	}
	out := make(map[string]kube.KusoEnvironment, len(envs))
	for i := range envs {
		out[envs[i].Name] = envs[i]
	}
	return out
}

// TestPatchService_PropagatesScalarFieldsToAllEnvs covers the common
// save flow: a Port/Runtime/Command/Resources edit on the service must
// land on every production-shaped env CR (production + staging here),
// because the chart renders each of those off the env CR.
func TestPatchService_PropagatesScalarFieldsToAllEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 8080, Runtime: "dockerfile"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "stage", "alpha-web-staging"),
	)

	port := int32(3000)
	runtime := "worker"
	cmd := []string{"node", "worker.js"}
	resources := map[string]any{"requests": map[string]any{"cpu": "250m"}}
	if _, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		Port:      &port,
		Runtime:   &runtime,
		Command:   &cmd,
		Resources: &resources,
	}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}

	envs := envByName(t, s, "alpha", "web")
	if len(envs) != 2 {
		t.Fatalf("expected 2 envs, got %d", len(envs))
	}
	for name, env := range envs {
		if env.Spec.Port != 3000 {
			t.Errorf("%s: port = %d, want 3000", name, env.Spec.Port)
		}
		if env.Spec.Runtime != "worker" {
			t.Errorf("%s: runtime = %q, want worker", name, env.Spec.Runtime)
		}
		if len(env.Spec.Command) != 2 || env.Spec.Command[0] != "node" {
			t.Errorf("%s: command = %v, want [node worker.js]", name, env.Spec.Command)
		}
		if env.Spec.Resources == nil {
			t.Errorf("%s: resources not propagated", name)
		}
	}
}

// The CLI addresses services by CR name ("alpha-web"); env CRs carry the
// short service label, so propagation must match on the short form.
func TestPatchService_CRNamePropagatesToEnvs(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 8080, Runtime: "dockerfile"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	port := int32(3000)
	if _, err := s.PatchService(context.Background(), "alpha", "alpha-web", PatchServiceRequest{Port: &port}); err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	for name, env := range envByName(t, s, "alpha", "web") {
		if env.Spec.Port != 3000 {
			t.Errorf("%s: port = %d, want 3000", name, env.Spec.Port)
		}
	}
}

// (Scale-skips-preview is already covered by
// TestPatchService_ScaleDoesNotTouchPreviewEnvs in projects_test.go.)
