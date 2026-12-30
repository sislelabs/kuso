package projects

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// SEC-2: a runtime=image service may not run another project's image from
// the in-cluster registry (kubelets pull it with the all-repo node
// credential).
func TestAddService_RejectsForeignInClusterImage(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}))
	_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name: "steal", Runtime: "image", Port: 8080,
		Image: &ServiceImageSpec{Repository: "kuso-registry.kuso.svc.cluster.local:5000/beta/api", Tag: "abc"},
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign in-cluster image: err = %v, want ErrInvalid", err)
	}
	if _, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name: "own", Runtime: "image", Port: 8080,
		Image: &ServiceImageSpec{Repository: "kuso-registry.kuso.svc.cluster.local:5000/alpha/api", Tag: "abc"},
	}); err != nil {
		t.Fatalf("own in-cluster image: %v", err)
	}
}

// change-2: the same rule where one environment is given an image: set
// directly, and promoted from an environment that runs one.
func TestEnvImage_RejectsForeignInClusterImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const foreign, own = "kuso-registry.kuso.svc.cluster.local:5000/beta/api", "kuso-registry.kuso.svc.cluster.local:5000/alpha/web"
	s := imageDeployService(t, nil, nil)
	if err := s.SetEnvironmentImage(ctx, "alpha", "web", "staging", foreign, "v1"); !errors.Is(err, ErrInvalid) {
		t.Errorf("set another project's image on staging: err = %v, want ErrInvalid", err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-staging"].Spec.Image.Repository; got == foreign {
		t.Error("staging runs another project's image")
	}
	if err := s.SetEnvironmentImage(ctx, "alpha", "web", "staging", own, "v1"); err != nil {
		t.Errorf("set this project's image on staging: %v", err)
	}

	s = imageDeployService(t, nil, func(e *kube.KusoEnvironment) {
		e.Spec.Image.Repository = foreign
		liveOn(foreign + ":v1")(e)
	})
	if _, err := s.PromoteImage(ctx, "alpha", "web", PromoteRequest{From: "staging", Force: true, AllowExec: true}); !errors.Is(err, ErrInvalid) {
		t.Errorf("promote another project's image: err = %v, want ErrInvalid", err)
	}
	if got := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Image.Repository; got == foreign {
		t.Error("production runs another project's image")
	}
}
