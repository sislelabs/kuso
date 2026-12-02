package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// The rehearsal switch is a production gate: editing the hook's command
// must not quietly turn it off, and it reaches the production env.
func TestPatchService_ReleaseRehearseKeptAcrossCommandEdits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/x/y", DefaultBranch: "main"},
		BaseDomain:  "alpha.example.com",
	}))
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{
		Name: "web", Runtime: "image", Port: 3000,
		Image:   &ServiceImageSpec{Repository: "ghcr.io/x/y", Tag: "v1"},
		Release: &PatchReleaseRequest{Command: []string{"migrate"}, Rehearse: new(true)},
	}); err != nil {
		t.Fatalf("AddService: %v", err)
	}
	svc, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{
		Release: &PatchReleaseRequest{Command: []string{"migrate", "--all"}},
	})
	if err != nil {
		t.Fatalf("patch command: %v", err)
	}
	if svc.Spec.Release == nil || !svc.Spec.Release.Rehearse {
		t.Fatalf("a command edit dropped rehearse: %+v", svc.Spec.Release)
	}

	svc, err = s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Release: &PatchReleaseRequest{Rehearse: new(false)}})
	if err != nil {
		t.Fatalf("switch off: %v", err)
	}
	if svc.Spec.Release == nil || svc.Spec.Release.Rehearse || len(svc.Spec.Release.Command) != 2 {
		t.Fatalf("rehearse-only patch should keep the hook and switch rehearse off: %+v", svc.Spec.Release)
	}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Release: &PatchReleaseRequest{Rehearse: new(true)}}); err != nil {
		t.Fatalf("switch on: %v", err)
	}
	env, err := s.GetEnvironment(ctx, "alpha", "alpha-web-production")
	if err != nil {
		t.Fatalf("get env: %v", err)
	}
	if env.Spec.Release == nil || !env.Spec.Release.Rehearse {
		t.Fatalf("production env did not get rehearse: %+v", env.Spec.Release)
	}

	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Release: &PatchReleaseRequest{Clear: true}}); err != nil {
		t.Fatalf("clear: %v", err)
	}
	_, err = s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Release: &PatchReleaseRequest{Rehearse: new(true)}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("rehearse without a hook: got %v, want ErrInvalid", err)
	}
}
