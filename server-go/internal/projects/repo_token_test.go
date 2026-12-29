package projects

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// Moving a service to another git host without a new token must drop the
// old reference: git offers stored credentials to whatever host answers 401.
func TestPatchService_HostChangeDropsStoredToken(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Project: "alpha",
			Repo:    &kube.KusoRepoRef{URL: "https://github.com/acme/private.git", TokenSecret: "alpha-web-repo-token"},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	_, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{
		Repo: &PatchRepoRequest{URL: "https://git.example.org/acme/private.git"},
	})
	if err != nil {
		t.Fatalf("PatchService: %v", err)
	}
	svc, _ := s.GetService(context.Background(), "alpha", "web")
	if svc.Spec.Repo.TokenSecret != "" {
		t.Errorf("token reference survived a host change: %q", svc.Spec.Repo.TokenSecret)
	}
}
