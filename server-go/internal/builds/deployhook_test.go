package builds

import (
	"context"
	"errors"
	"sort"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDeployHook_EnableVerifyRotateDisable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("shop", "main", "https://github.com/acme/api", 0), seedService("shop", "api"))

	if tok, err := s.DeployHookToken(ctx, "shop", "api"); err != nil || tok != "" {
		t.Fatalf("before enable: token=%q err=%v, want none", tok, err)
	}
	if s.VerifyDeployHook(ctx, "shop", "api", "") {
		t.Fatal("an empty token must never verify, enabled or not")
	}

	tok, err := s.EnsureDeployHook(ctx, "shop", "api", false)
	if err != nil {
		t.Fatalf("enable: %v", err)
	}
	if len(tok) < 32 {
		t.Fatalf("token %q is too short to be a secret", tok)
	}
	again, _ := s.EnsureDeployHook(ctx, "shop", "api", false)
	if again != tok {
		t.Error("enabling twice must return the same token, or the URL the user already pasted breaks")
	}
	if !s.VerifyDeployHook(ctx, "shop", "api", tok) {
		t.Error("the issued token must verify")
	}
	if s.VerifyDeployHook(ctx, "shop", "api", tok+"x") || s.VerifyDeployHook(ctx, "shop", "other", tok) {
		t.Error("a wrong token or another service must not verify")
	}

	rotated, err := s.EnsureDeployHook(ctx, "shop", "api", true)
	if err != nil || rotated == tok {
		t.Fatalf("rotate: token=%q err=%v, want a new token", rotated, err)
	}
	if s.VerifyDeployHook(ctx, "shop", "api", tok) {
		t.Error("the old token must stop working after a rotate")
	}

	if err := s.DeleteDeployHook(ctx, "shop", "api"); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if s.VerifyDeployHook(ctx, "shop", "api", rotated) {
		t.Error("no token verifies once the hook is disabled")
	}
}

func TestDeployHook_UnknownServiceIsNotFound(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("shop", "main", "https://github.com/acme/api", 0))
	if _, err := s.EnsureDeployHook(context.Background(), "shop", "ghost", false); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}
}

// alpha/pay-api and alpha-pay/api name the same Secret in the home
// namespace; the second project must not read, rotate or delete the first's.
func TestDeployHook_CollidingNamesStayWithTheirProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/acme/a", 0),
		seedProject("alpha-pay", "main", "https://github.com/acme/b", 0),
		seedService("alpha", "pay-api"),
	)
	tok, err := s.EnsureDeployHook(ctx, "alpha", "pay-api", false)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.EnsureDeployHook(ctx, "alpha-pay", "api", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("alpha-pay rotated alpha's hook: %q %v", got, err)
	}
	if got, err := s.DeployHookToken(ctx, "alpha-pay", "api"); got != "" || err != nil {
		t.Errorf("alpha-pay reads alpha's token: %q %v", got, err)
	}
	if s.VerifyDeployHook(ctx, "alpha-pay", "api", tok) {
		t.Error("alpha's token triggers alpha-pay/api")
	}
	if err := s.DeleteDeployHook(ctx, "alpha-pay", "api"); err != nil {
		t.Errorf("delete: %v", err)
	}
	if !s.VerifyDeployHook(ctx, "alpha", "pay-api", tok) {
		t.Error("alpha-pay changed alpha's hook")
	}
}

// A push to a branch no environment tracks must not start a build.
func TestDeployedBranches_DefaultPlusEnvBranches(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/api", 0),
		seedService("shop", "api"),
		seedEnv("shop", "api", "production", ""),
		seedEnv("shop", "api", "staging", "develop"),
	)
	got, err := s.DeployedBranches(context.Background(), "shop", "api")
	if err != nil {
		t.Fatalf("DeployedBranches: %v", err)
	}
	sort.Strings(got)
	if len(got) != 2 || got[0] != "develop" || got[1] != "main" {
		t.Errorf("branches = %v, want [develop main]", got)
	}
}

// S9-2: the hook has a webhook secret apart from its token, kept across
// enables, replaced by a rotate, and added to a hook made before it.
func TestDeployHook_WebhookSecretIsNotTheToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("shop", "main", "https://github.com/acme/api", 0), seedService("shop", "api"))
	tok, err := s.EnsureDeployHook(ctx, "shop", "api", false)
	if err != nil {
		t.Fatal(err)
	}
	sec, err := s.DeployHookWebhookSecret(ctx, "shop", "api")
	if err != nil || len(sec) < 32 || sec == tok {
		t.Fatalf("webhook secret %q err %v, want its own secret", sec, err)
	}
	if _, err := s.EnsureDeployHook(ctx, "shop", "api", false); err != nil || mustSecret(t, s) != sec {
		t.Error("enabling again changed the webhook secret")
	}
	if _, err := s.EnsureDeployHook(ctx, "shop", "api", true); err != nil || mustSecret(t, s) == sec {
		t.Errorf("rotate kept the webhook secret (err %v)", err)
	}

	old, _ := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, DeployHookSecretName("shop", "api"), metav1.GetOptions{})
	delete(old.Data, deployHookWebhookSecretKey)
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Update(ctx, old, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := mustSecret(t, s); got != "" {
		t.Fatalf("old hook has secret %q", got)
	}
	again, err := s.EnsureDeployHook(ctx, "shop", "api", false)
	if err != nil || again != string(old.Data[deployHookTokenKey]) || len(mustSecret(t, s)) < 32 {
		t.Errorf("enabling an old hook: token kept %v, secret %q, err %v", again == string(old.Data[deployHookTokenKey]), mustSecret(t, s), err)
	}
}

func mustSecret(t *testing.T, s *Service) string {
	t.Helper()
	v, err := s.DeployHookWebhookSecret(context.Background(), "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	return v
}
