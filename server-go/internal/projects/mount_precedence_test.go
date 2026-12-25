package projects

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func TestSetEnvValue_BeatsWhatAnAddonPublishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		atBirth []string
		steps   []string
	}{
		{"subscribed, then set", nil, []string{"sub", "DATABASE_URL"}},
		{"set, then subscribed", nil, []string{"DATABASE_URL", "sub"}},
		{"created with the addon, then set", []string{"db"}, []string{"DATABASE_URL"}},
		{"addon mounted after the service's secret by an older version", nil, []string{"OTHER", "sub", "old order", "DATABASE_URL"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := fakeServiceWithSecrets(t, []runtime.Object{secretOf("alpha-db-conn", map[string]string{"DATABASE_URL": "postgres://addon"})}, seedAddon("alpha", "db", "postgres"),
				seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com", DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/o/p", DefaultBranch: "main"}}))
			s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-db-conn"}, nil }
			first := append([]string{}, tc.atBirth...)
			if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 8080, SubscribedAddons: &first}); err != nil {
				t.Fatal(err)
			}
			for _, step := range tc.steps {
				var err error
				switch step {
				case "sub":
					_, err = s.SetSubscribedAddons(ctx, "alpha", "web", []string{"db"}, nil)
				case "old order":
					_, err = s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
						e.Spec.EnvFromSecrets = []string{"alpha-web-secrets", "alpha-db-conn"}
						return nil
					})
				default:
					_, err = s.SetEnvValue(ctx, "alpha", "web", step, "postgres://user")
				}
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
			}
			if got, from := storedPodEnv(t, s, "alpha-web-production"); got["DATABASE_URL"] != "postgres://user" {
				t.Errorf("the container gets %q from %v, want the value someone set", got["DATABASE_URL"], from)
			}
		})
	}
}

func TestSetEnvValue_LeavesTheOrderOfOtherEnvsAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := unsetFixture(t, secretOf("alpha-db-conn", map[string]string{"DATABASE_URL": "postgres://addon"}))
	order := []string{"alpha-web-secrets", "alpha-db-conn"}
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
		e.Spec.EnvFromSecrets = order
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "UNRELATED", "1"); err != nil {
		t.Fatal(err)
	}
	if _, from := storedPodEnv(t, s, "alpha-web-production"); from[0] != order[0] || from[1] != order[1] {
		t.Errorf("setting a variable no addon publishes reordered the mounts to %v", from)
	}
}
