package addons

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// R1 of docs/design/ENVIRONMENTS.md: an addon add anywhere in the project
// re-derives every env's envFromSecrets. On a staging env relabelled to the
// base service (service=web) the old derivation mounted alpha-web-secrets
// (production's values) and dropped the copy's own second layer. The
// managed-secrets annotation is the list.
func TestRefresh_MigratedEnvKeepsItsManagedSecrets(t *testing.T) {
	t.Parallel()
	own := []string{"alpha-web-staging-secrets", "alpha-web-staging-staging-secrets"}
	migrated := seedEnvWithSecrets("alpha", "web", "staging", "alpha-web-staging-production", nil,
		append([]string{"alpha-db-staging-conn"}, own...))
	migrated.obj.SetAnnotations(map[string]string{kube.AnnManagedSecrets: own[0] + "," + own[1]})
	s := fakeService(t,
		seedProj("alpha"),
		seedLabeledAddon("alpha", "db", "postgres"),
		seedCloneAddon("alpha", "db-staging", "postgres", "staging"),
		seedEnvWithSecrets("alpha", "web", "production", "alpha-web-production", nil, []string{"alpha-db-conn", "alpha-web-secrets"}),
		migrated,
	)
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "cache", Kind: "redis"}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	env, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-staging-production")
	if err != nil {
		t.Fatal(err)
	}
	got := env.Spec.EnvFromSecrets
	if slices.Contains(got, "alpha-web-secrets") {
		t.Errorf("staging mounts production's service Secret: %v", got)
	}
	for _, n := range own {
		if !slices.Contains(got, n) {
			t.Errorf("staging lost its own managed Secret %s: %v", n, got)
		}
	}
	prod, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-web-production")
	if !slices.Contains(prod.Spec.EnvFromSecrets, "alpha-web-secrets") {
		t.Errorf("production lost its service Secret: %v", prod.Spec.EnvFromSecrets)
	}
}
