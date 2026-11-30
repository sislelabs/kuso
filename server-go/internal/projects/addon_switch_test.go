package projects

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

func switchRef(name, secret string) kube.KusoEnvVar {
	return kube.KusoEnvVar{Name: name, ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": "DATABASE_URL"}}}
}

func TestSwitchAddon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil,
		seedProject("acme", kube.KusoProjectSpec{}),
		seedService("acme", "explicit", kube.KusoServiceSpec{Project: "acme", SubscribedAddons: []string{"cache", "db"}, SharedEnvKeys: []string{}}),
		seedService("acme", "qualified", kube.KusoServiceSpec{Project: "acme", SubscribedAddons: []string{"acme-db"}, SharedEnvKeys: []string{}}),
		seedService("acme", "all", kube.KusoServiceSpec{Project: "acme", SharedEnvKeys: []string{}}),
		seedService("acme", "refs", kube.KusoServiceSpec{Project: "acme", SubscribedAddons: []string{}, SharedEnvKeys: []string{}, EnvVars: []kube.KusoEnvVar{switchRef("DSN", "acme-db-conn"), {Name: "A", Value: "b"}}}),
		seedService("acme", "other", kube.KusoServiceSpec{Project: "acme", SubscribedAddons: []string{"cache"}, SharedEnvKeys: []string{}}),
		seedEnvSpec("acme", "explicit", "production", "acme-explicit-production", kube.KusoEnvironmentSpec{Kind: "production", EnvFromSecrets: []string{"acme-db-conn", "acme-cache-conn"}}),
		seedEnvSpec("acme", "refs", "production", "acme-refs-production", kube.KusoEnvironmentSpec{Kind: "production", EnvVars: []kube.KusoEnvVar{switchRef("DSN", "acme-db-conn")}}),
		seedServiceCron("acme-explicit-nightly", "acme-explicit", "nightly", "service"),
	)
	conns := []string{"acme-cache-conn", "acme-db-conn", "acme-db17-conn"}
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return conns, nil }
	s.AutoMountConnSecrets = func(context.Context, string) ([]string, error) {
		return []string{"acme-cache-conn", "acme-db17-conn"}, nil
	}

	changed, err := s.SwitchAddon(ctx, "acme", "db", "db17")
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(changed)
	if !slices.Equal(changed, []string{"all", "explicit", "qualified", "refs"}) {
		t.Errorf("changed = %v", changed)
	}
	for svc, want := range map[string][]string{"explicit": {"cache", "db17"}, "qualified": {"db17"}, "all": {"cache", "db17"}, "refs": {}, "other": {"cache"}} {
		got, err := s.GetService(ctx, "acme", svc)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got.Spec.SubscribedAddons, want) {
			t.Errorf("%s subscribes to %v, want %v", svc, got.Spec.SubscribedAddons, want)
		}
	}
	refs, _ := s.GetService(ctx, "acme", "refs")
	if got := secretRefName(refs.Spec.EnvVars[0].ValueFrom); got != "acme-db17-conn" || refs.Spec.EnvVars[1].Value != "b" {
		t.Errorf("env vars = %+v", refs.Spec.EnvVars)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-explicit-production")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(env.Spec.EnvFromSecrets, "acme-db17-conn") || slices.Contains(env.Spec.EnvFromSecrets, "acme-db-conn") {
		t.Errorf("env mounts %v", env.Spec.EnvFromSecrets)
	}
	renv, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-refs-production")
	if len(renv.Spec.EnvVars) == 0 || secretRefName(renv.Spec.EnvVars[0].ValueFrom) != "acme-db17-conn" {
		t.Errorf("env refs = %+v", renv.Spec.EnvVars)
	}
	cron, _ := s.Kube.GetKusoCron(ctx, "kuso", "acme-explicit-nightly")
	if !slices.Contains(cron.Spec.EnvFromSecrets, "acme-db17-conn") || slices.Contains(cron.Spec.EnvFromSecrets, "acme-db-conn") {
		t.Errorf("cron mounts %v", cron.Spec.EnvFromSecrets)
	}

	if again, err := s.SwitchAddon(ctx, "acme", "db", "db17"); err != nil || len(again) != 0 {
		t.Errorf("repeat: %v %v", again, err)
	}
	if back, err := s.SwitchAddon(ctx, "acme", "db17", "db"); err != nil || len(back) != 4 {
		t.Errorf("back: %v %v", back, err)
	}
	if got, _ := s.GetService(ctx, "acme", "refs"); secretRefName(got.Spec.EnvVars[0].ValueFrom) != "acme-db-conn" {
		t.Error("refs did not move back")
	}
}
