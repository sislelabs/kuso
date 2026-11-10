package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// Service-driven propagation rebuilt an env's envFromSecrets from the env's
// CURRENT list, so it could preserve a clone but never restore one. The
// addon-driven refresh got a re-assert-from-labels fix (v0.25.9); this path
// didn't, and preview envs kept losing their clone on every `env set` /
// subscribe until an explicit ${{ db-pr-N.* }} ref masked it.
func TestPropagate_RestoresEnvCloneConn(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("gadgets", kube.KusoProjectSpec{}),
		seedService("gadgets", "api", kube.KusoServiceSpec{SubscribedAddons: []string{"db"}}),
		seedEnv("gadgets", "api", "preview-pr-52", "flow/x", "gadgets-api-pr-52"),
		seedGroupAddon("gadgets", "db-pr-52", "postgres", "preview-pr-52", "db"),
	)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-cache-conn", "gadgets-db-conn", "gadgets-psdb-conn"}, nil
	}
	s.ReferenceableConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-cache-conn", "gadgets-db-conn", "gadgets-psdb-conn", "gadgets-db-pr-52-conn"}, nil
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-pr-52")
	if err != nil {
		t.Fatal(err)
	}
	// The damaged state: the clone is gone, the production source has crept in.
	envCR.Spec.EnvFromSecrets = []string{"gadgets-cache-conn", "gadgets-db-conn", "gadgets-api-secrets"}
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", envCR); err != nil {
		t.Fatal(err)
	}

	if _, err := s.SetSubscribedAddons(context.Background(), "gadgets", "api", []string{"db", "psdb", "cache"}, nil); err != nil {
		t.Fatalf("SetSubscribedAddons: %v", err)
	}

	after, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-api-pr-52")
	if err != nil {
		t.Fatal(err)
	}
	got := after.Spec.EnvFromSecrets
	if !slices.Contains(got, "gadgets-db-pr-52-conn") {
		t.Errorf("the preview's own clone was not restored: %v", got)
	}
	if slices.Contains(got, "gadgets-db-conn") {
		t.Errorf("the preview still mounts the PRODUCTION source its clone replaces: %v", got)
	}
	if !slices.Contains(got, "gadgets-psdb-conn") || !slices.Contains(got, "gadgets-cache-conn") {
		t.Errorf("subscribed project-level addons must still mount: %v", got)
	}
	if ci, pi := slices.Index(got, "gadgets-db-pr-52-conn"), slices.Index(got, "gadgets-psdb-conn"); ci >= 0 && pi >= 0 && ci < pi {
		t.Errorf("clone must be ordered after project-level conns: %v", got)
	}
}

// D1/ISO-6: a service save on a named env mounted every env-scoped conn by
// name, so gadgets-frontend-staging (subscribed to nothing) gained the
// staging DB clone. A clone is now only ADDED when its recorded source is
// subscribed. One a named env already mounts is kept (a running staging app
// may depend on it); a preview drops it.
func TestPropagate_EnvClonesFollowSubscription(t *testing.T) {
	t.Parallel()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("gadgets", kube.KusoProjectSpec{}),
		seedService("gadgets", "frontend", kube.KusoServiceSpec{SubscribedAddons: []string{}}),
		seedEnv("gadgets", "frontend", "staging", "dev", "gadgets-frontend-staging"),
		seedEnv("gadgets", "frontend", "preview-pr-5", "feat", "gadgets-frontend-pr-5"),
		seedGroupAddon("gadgets", "db-staging", "postgres", "staging", "db"),
		seedGroupAddon("gadgets", "queue-staging", "redis", "staging", "queue"),
		seedGroupAddon("gadgets", "cache-staging", "redis", "staging", "cache"),
		seedGroupAddon("gadgets", "db-pr-5", "postgres", "preview-pr-5", "db"),
	)
	prev, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-frontend-pr-5")
	if err != nil {
		t.Fatal(err)
	}
	prev.Spec.EnvFromSecrets = []string{"gadgets-db-pr-5-conn"}
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", prev); err != nil {
		t.Fatal(err)
	}
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"gadgets-cache-conn", "gadgets-db-conn"}, nil
	}
	envCR, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-frontend-staging")
	if err != nil {
		t.Fatal(err)
	}
	envCR.Spec.EnvFromSecrets = []string{"gadgets-db-staging-conn", "gadgets-frontend-secrets"}
	if _, err := s.Kube.UpdateKusoEnvironment(context.Background(), "kuso", envCR); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetSubscribedAddons(context.Background(), "gadgets", "frontend", []string{"cache"}, nil); err != nil {
		t.Fatalf("SetSubscribedAddons: %v", err)
	}
	after, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-frontend-staging")
	if err != nil {
		t.Fatal(err)
	}
	got := after.Spec.EnvFromSecrets
	if !slices.Contains(got, "gadgets-db-staging-conn") {
		t.Errorf("a save unmounted the staging DB clone the env already used: %v", got)
	}
	if slices.Contains(got, "gadgets-queue-staging-conn") {
		t.Errorf("unsubscribed clone was added: %v", got)
	}
	if !slices.Contains(got, "gadgets-cache-staging-conn") || slices.Contains(got, "gadgets-cache-conn") {
		t.Errorf("subscribed clone must replace its source: %v", got)
	}
	pv, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "gadgets-frontend-pr-5")
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(pv.Spec.EnvFromSecrets, "gadgets-db-pr-5-conn") {
		t.Errorf("preview kept an unsubscribed clone: %v", pv.Spec.EnvFromSecrets)
	}
}
