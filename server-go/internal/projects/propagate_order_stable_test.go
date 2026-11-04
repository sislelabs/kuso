package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// Re-propagating an unchanged addon subscription must not reorder the env's
// envFromSecrets: the pod template hashes the list in order, so a reorder is a
// rollout with no change in content. Companion to the addon-refresh test in
// the addons package — both writers must agree on "same set, same order".
func TestPropagate_UnchangedSubscriptionKeepsEnvFromOrder(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("gadgets", kube.KusoProjectSpec{}),
		seedService("gadgets", "api", kube.KusoServiceSpec{SubscribedAddons: []string{"cache", "psdb", "queue", "storage"}}),
		seedEnv("gadgets", "api", "production", "production", "gadgets-api-production"),
	)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-cache-conn", "gadgets-psdb-conn", "gadgets-queue-conn", "gadgets-storage-conn"}, nil
	}
	before := []string{
		"gadgets-cache-conn", "gadgets-queue-conn", "gadgets-storage-conn",
		"gadgets-api-secrets", "gadgets-api-production-secrets", "gadgets-psdb-conn",
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-production")
	if err != nil {
		t.Fatal(err)
	}
	envCR.Spec.EnvFromSecrets = slices.Clone(before)
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", envCR); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetSubscribedAddons(context.Background(), "gadgets", "api", []string{"cache", "psdb", "queue", "storage"}, nil); err != nil {
		t.Fatalf("SetSubscribedAddons: %v", err)
	}

	after, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-production")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(after.Spec.EnvFromSecrets, before) {
		t.Fatalf("propagation reordered an unchanged set (this rolls every pod):\n before %v\n after  %v", before, after.Spec.EnvFromSecrets)
	}
}
