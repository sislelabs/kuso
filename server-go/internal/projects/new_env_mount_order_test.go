package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// The service's Secret can hold production's DATABASE_URL. An environment
// with its own database must use that from its first pod, not only after some
// later write reorders the mounts.
func TestNewEnvironmentUsesItsOwnAddonFromTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	setup := func(t *testing.T) *Service {
		prod := seedEnv("alpha", "web", "production", "main", "alpha-web-production")
		prod.obj.Object["spec"].(map[string]any)["envFromSecrets"] = []any{"alpha-db-conn", "alpha-web-secrets"}
		s := fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com", DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "dockerfile", Port: 3000}),
			prod, seedAddon("alpha", "db", "postgres"))
		s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-db-conn"}, nil }
		s.EnvAddons = func(context.Context, string, string, []string, bool) ([]string, map[string]string, error) {
			return []string{"alpha-db-staging-conn"}, map[string]string{"alpha-db-conn": "alpha-db-staging-conn"}, nil
		}
		return s
	}
	check := func(t *testing.T, s *Service, name string) {
		t.Helper()
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		from := env.Spec.EnvFromSecrets
		if len(from) < 2 || from[len(from)-1] != "alpha-db-staging-conn" {
			t.Errorf("mounts are %v, want the environment's own alpha-db-staging-conn last", from)
		}
		if slices.Contains(from, "alpha-db-conn") {
			t.Errorf("mounts are %v, want production's database gone", from)
		}
	}
	t.Run("one service", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"}); err != nil {
			t.Fatal(err)
		}
		check(t, s, "alpha-web-staging")
	})
	t.Run("every service", func(t *testing.T) {
		t.Parallel()
		s := setup(t)
		if _, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "staging"}); err != nil {
			t.Fatal(err)
		}
		check(t, s, "alpha-web-staging-production")
	})
}
