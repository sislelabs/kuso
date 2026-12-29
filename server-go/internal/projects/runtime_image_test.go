package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// A service that builds its own image must not hand a new environment the
// registry image it ran before; undoing the change brings that image back.
func TestRuntimeChangeDropsTheRegistryImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com",
		DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/o/p", DefaultBranch: "main"}}))
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "image", Port: 8080, Image: &ServiceImageSpec{Repository: "ghcr.io/a/old", Tag: "v1"}}); err != nil {
		t.Fatal(err)
	}
	was, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err != nil {
		t.Fatal(err)
	}
	toDockerfile := PatchServiceRequest{Runtime: new("dockerfile")}
	undo, ok := inversePatch(toDockerfile, was.Spec)
	if !ok {
		t.Fatal("not undoable")
	}
	svc, err := s.PatchService(ctx, "alpha", "web", toDockerfile)
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Image != nil {
		t.Errorf("service image = %+v, want none", svc.Spec.Image)
	}
	prod, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if prod.Spec.Image == nil || prod.Spec.Image.Tag != "v1" {
		t.Errorf("production image = %+v, want v1 kept until a build lands", prod.Spec.Image)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"}); err != nil {
		t.Fatal(err)
	}
	staging, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if staging.Spec.Image != nil {
		t.Errorf("new environment starts on %+v", staging.Spec.Image)
	}
	if svc, err = s.PatchService(ctx, "alpha", "web", undo); err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Runtime != "image" || svc.Spec.Image == nil || svc.Spec.Image.Tag != "v1" {
		t.Errorf("after undo: runtime %s image %+v", svc.Spec.Runtime, svc.Spec.Image)
	}
}
