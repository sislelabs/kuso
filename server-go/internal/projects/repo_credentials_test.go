package projects

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Credentials pasted into a repo URL must end up in the service's Secret,
// with the user name GitLab deploy tokens need, never in the spec.
func TestRepoURLCredentialsGoToTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{
		DefaultRepo: &kube.KusoRepoRef{URL: "https://dep:inherited@gitlab.com/x/y", DefaultBranch: "main"},
	}))
	check := func(step string, svc *kube.KusoService, err error, url, user, token string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if svc.Spec.Repo.URL != url || svc.Spec.Repo.TokenSecret == "" {
			t.Fatalf("%s: repo = %+v, want %s and a tokenSecret", step, *svc.Spec.Repo, url)
		}
		sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, svc.Spec.Repo.TokenSecret, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if u, tok := string(sec.Data[kube.RepoUserSecretKey]), string(sec.Data[kube.RepoTokenSecretKey]); u != user || tok != token {
			t.Fatalf("%s: secret holds %q:%q, want %q:%q", step, u, tok, user, token)
		}
	}
	svc, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile"})
	check("create from the project's repo", svc, err, "https://gitlab.com/x/y", "dep", "inherited")
	patch := func(url, token string) (*kube.KusoService, error) {
		return s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Repo: &PatchRepoRequest{URL: url, Branch: "main", Token: token}})
	}
	svc, err = patch("https://dep2:new@gitlab.com/x/y", "")
	check("patch", svc, err, "https://gitlab.com/x/y", "dep2", "new")
	for _, c := range []struct{ url, user string }{
		{"https://dep3@gitlab.com/x/y", "dep3"}, {"https://dep4:old@gitlab.com/x/y", "dep4"},
		{"https://glpat-old@gitlab.com/x/y", ""}, {"https://old:x-oauth-basic@gitlab.com/x/y", ""},
	} {
		svc, err = patch(c.url, "separate")
		check("a token next to "+c.url, svc, err, "https://gitlab.com/x/y", c.user, "separate")
	}

	// A service from before keeps its URL on an unrelated save, and loses
	// the credentials in it once a token is set.
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(svc *kube.KusoService) error {
		svc.Spec.Repo.URL, svc.Spec.Repo.TokenSecret = "https://dep:old@gitlab.com/x/y", ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if svc, err = patch("https://gitlab.com/x/y", ""); err != nil || svc.Spec.Repo.URL != "https://dep:old@gitlab.com/x/y" {
		t.Fatalf("echo of a redacted URL: %v, %+v", err, svc)
	}
	svc, err = patch("https://gitlab.com/x/y", "glpat")
	check("set a token", svc, err, "https://gitlab.com/x/y", "", "glpat")

	// The stored token must not follow the repo onto plain http, and
	// credentials that would change the URL's host are refused.
	if svc, err = patch("http://gitlab.com/x/y", ""); err != nil || svc.Spec.Repo.TokenSecret != "" {
		t.Fatalf("https to http kept the token: %v, %+v", err, svc)
	}
	for _, token := range []string{"", "separate"} {
		if _, err = patch("https://evil.example#:tok@gitlab.com/x/y", token); !errors.Is(err, ErrInvalid) {
			t.Fatalf("credentials naming a host, token %q: %v", token, err)
		}
	}
}
