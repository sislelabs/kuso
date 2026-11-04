package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// The exact incident: gadgets/api was subscribed to the external `psdb` addon
// at SERVICE level. Propagation appended gadgets-psdb-conn to every env's
// envFromSecrets — after staging's own gadgets-db-staging-conn. Both publish
// DIRECT_URL; envFrom is last-source-wins; staging's migration release hook
// ran against production's admin DSN.
//
// Subscribing at service level is legitimate (production needs psdb). The env's
// own clone simply has to come last so it wins the key collision.
func TestPropagate_SubscribingProjectAddonKeepsEnvCloneLast(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("gadgets", kube.KusoProjectSpec{}),
		seedService("gadgets", "api", kube.KusoServiceSpec{SubscribedAddons: []string{"db"}}),
		seedEnv("gadgets", "api", "staging", "stage", "gadgets-api-staging"),
	)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-db-conn", "gadgets-psdb-conn"}, nil
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-staging")
	if err != nil {
		t.Fatal(err)
	}
	envCR.Spec.EnvFromSecrets = []string{"gadgets-cache-staging-conn", "gadgets-db-staging-conn", "gadgets-api-secrets"}
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", envCR); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetSubscribedAddons(context.Background(), "gadgets", "api", []string{"db", "psdb"}, nil); err != nil {
		t.Fatalf("SetSubscribedAddons: %v", err)
	}

	after, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-staging")
	if err != nil {
		t.Fatal(err)
	}
	got := after.Spec.EnvFromSecrets
	ci, pi := slices.Index(got, "gadgets-db-staging-conn"), slices.Index(got, "gadgets-psdb-conn")
	if ci < 0 || pi < 0 {
		t.Fatalf("expected both the clone and psdb mounted on staging, got %v", got)
	}
	if ci < pi {
		t.Errorf("staging's own clone is listed before gadgets-psdb-conn — last-source-wins hands "+
			"DIRECT_URL to psdb, i.e. production's admin DSN.\nenvFromSecrets = %v", got)
	}
}
