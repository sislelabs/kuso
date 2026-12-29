package projects

import (
	"context"
	"slices"
	"testing"

	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// CON-3: provisioning an env's addons takes seconds; a save made in them only
// reaches the envs that exist. The new env must still end up on it.
func TestAddEnvironment_TakesSavesMadeWhileProvisioning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Runtime: "dockerfile", Port: 3000, SharedEnvKeys: []string{}, SubscribedAddons: []string{"pg"},
			EnvVars: []kube.KusoEnvVar{{Name: "A", Value: "1"}},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedAddon("alpha", "pg", "postgres"),
	)
	s.Kube.Clientset = kubefake.NewSimpleClientset()
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"alpha-pg-conn"}, nil }
	s.EnvAddons = func(context.Context, string, string, []string, bool) ([]string, map[string]string, error) {
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(svc *kube.KusoService) error {
			svc.Spec.EnvVars[0].Value = "2"
			svc.Spec.Port = 4000
			svc.Spec.SubscribedAddons = []string{}
			return nil
		}); err != nil {
			t.Error(err)
		}
		return []string{"alpha-pg-staging-conn"}, map[string]string{"alpha-pg-conn": "alpha-pg-staging-conn"}, nil
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"}); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if err != nil {
		t.Fatal(err)
	}
	if len(env.Spec.EnvVars) != 1 || env.Spec.EnvVars[0].Value != "2" || env.Spec.Port != 4000 ||
		env.Spec.SubscribedAddons == nil || len(env.Spec.SubscribedAddons) != 0 {
		t.Errorf("vars %v port %d subs %v", env.Spec.EnvVars, env.Spec.Port, env.Spec.SubscribedAddons)
	}
	if slices.Contains(env.Spec.EnvFromSecrets, "alpha-pg-conn") {
		t.Errorf("unsubscribed conn mounted: %v", env.Spec.EnvFromSecrets)
	}
	if prod, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); prod.Spec.Port == 4000 {
		t.Error("levelling the new env wrote another one")
	}
}

// An addon added while the env was being provisioned was mounted on the envs
// that existed then; the new one needs a refresh of its own.
func TestAddEnvironment_TakesAddonsAddedWhileProvisioning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, added := range []bool{true, false} {
		s := fakeService(t,
			seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
			seedService("alpha", "web", kube.KusoServiceSpec{Runtime: "dockerfile", Port: 3000, SharedEnvKeys: []string{}}),
			seedAddon("alpha", "pg", "postgres"),
		)
		s.Kube.Clientset = kubefake.NewSimpleClientset()
		s.EnvAddons = func(context.Context, string, string, []string, bool) ([]string, map[string]string, error) {
			if added {
				cache := seedAddon("alpha", "cache", "redis")
				a := &kube.KusoAddon{}
				a.Name, a.Labels = "alpha-cache", cache.obj.GetLabels()
				a.Spec = kube.KusoAddonSpec{Project: "alpha", Kind: "redis"}
				if _, err := s.Kube.CreateKusoAddon(ctx, "kuso", a); err != nil {
					t.Error(err)
				}
			}
			return nil, nil, nil
		}
		refreshed := ""
		s.RefreshEnvAddons = func(_ context.Context, _, scope string) error { refreshed = scope; return nil }
		if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"}); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{true: "staging"}[added]; refreshed != want {
			t.Errorf("added=%v: refreshed scope %q, want %q", added, refreshed, want)
		}
	}
}

// A group's services are cloned as they are after its addons were copied.
func TestCreateEnvGroup_ClonesCurrentServiceSpec(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}, BaseDomain: "example.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Runtime: "dockerfile", Port: 3000, SharedEnvKeys: []string{}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	s.Kube.Clientset = kubefake.NewSimpleClientset()
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) {
		_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(svc *kube.KusoService) error {
			svc.Spec.Port = 4000
			return nil
		})
		return nil, err
	}
	if _, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "qa"}); err != nil {
		t.Fatal(err)
	}
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web-qa")
	if err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-qa-production")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Spec.Port != 4000 || env.Spec.Port != 4000 {
		t.Errorf("clone port %d, env port %d, want 4000", svc.Spec.Port, env.Spec.Port)
	}
}
