package projects

import (
	"context"
	"errors"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// An image service builds nothing: its new environment needs no branch and
// tracks production's, which an editor may deploy.
func TestAddEnvironment_ImageServiceNeedsNoBranch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "trunk"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", SharedEnvKeys: []string{}, SubscribedAddons: []string{},
			Image: &kube.KusoImage{Repository: "ghcr.io/acme/web", Tag: "v1"}}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Runtime: "dockerfile", SharedEnvKeys: []string{}, SubscribedAddons: []string{}}),
		seedEnv("alpha", "web", "production", "trunk", "alpha-web-production"),
	)
	s.Kube.Clientset = k8sfake.NewSimpleClientset()
	if f, err := s.NewEnvExecFields(ctx, "alpha", "web", CreateEnvRequest{Name: "staging"}); err != nil || len(f) != 0 {
		t.Errorf("editor's branch check: %v %v", f, err)
	}
	env, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	if env.Spec.Branch != "trunk" {
		t.Errorf("branch %q, want production's", env.Spec.Branch)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "api", CreateEnvRequest{Name: "staging"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("built service without a branch: %v", err)
	}
}
