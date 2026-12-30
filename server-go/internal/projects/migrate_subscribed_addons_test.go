package projects

import (
	"context"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func countWrites(s *Service) *map[string]int {
	writes := map[string]int{}
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if v := a.GetVerb(); v == "update" || v == "patch" || v == "create" {
			writes[a.GetResource().Resource]++
		}
		return false, nil, nil
	})
	return &writes
}

// Two services made the same way mount the same addons, whether or not a
// leader start fell between them, and the pass has nothing to write.
func TestAddService_ListsItsAddonsFromTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeServiceWithSecrets(t, nil, seedProject("p", kube.KusoProjectSpec{}), seedAddon("p", "db", "postgres"), seedAddon("p", "held", "postgres"))
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"p-db-conn", "p-held-conn"}, nil }
	s.AutoMountConnSecrets = func(context.Context, string) ([]string, error) { return []string{"p-db-conn"}, nil }
	add := func(name string) {
		t.Helper()
		if _, err := s.AddService(ctx, "p", CreateServiceRequest{Name: name, Runtime: "image", Image: &ServiceImageSpec{Repository: "nginx", Tag: "1"}, Port: 80}); err != nil {
			t.Fatal(err)
		}
	}
	add("s1")
	writes := countWrites(s)
	s.MigrateLegacySubscribedAddons(ctx, nil)
	if len(*writes) != 0 {
		t.Errorf("the pass wrote %v for a service that lists its addons", *writes)
	}
	add("s9")
	for _, name := range []string{"s1", "s9"} {
		svc, err := s.GetService(ctx, "p", name)
		if err != nil {
			t.Fatal(err)
		}
		if svc.Spec.SubscribedAddons == nil || !slices.Equal(svc.Spec.SubscribedAddons, []string{"db"}) {
			t.Errorf("%s subscribedAddons = %#v, want [db]", name, svc.Spec.SubscribedAddons)
		}
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-"+name+"-production")
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(env.Spec.EnvFromSecrets, "p-db-conn") || slices.Contains(env.Spec.EnvFromSecrets, "p-held-conn") {
			t.Errorf("%s mounts %v, want p-db-conn and not p-held-conn", name, env.Spec.EnvFromSecrets)
		}
	}
}

// A service from before lists were written at create costs one write of
// the service and one of its env, once.
func TestMigrateLegacySubscribedAddons_OneWriteEach(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// sharedEnvKeys is set, as the pass before this one leaves it.
	s := fakeServiceWithSecrets(t, nil,
		seedProject("p", kube.KusoProjectSpec{}), seedService("p", "web", kube.KusoServiceSpec{SharedEnvKeys: []string{}}),
		seedAddon("p", "db", "postgres"), seedAddon("p", "db3", "postgres"),
		withEnvFrom(seedEnv("p", "web", "production", "main", "p-web-production"), "p-db-conn"))
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"p-db-conn", "p-db3-conn"}, nil }
	s.AutoMountConnSecrets = func(context.Context, string) ([]string, error) { return nil, nil }
	writes := countWrites(s)
	s.MigrateLegacySubscribedAddons(ctx, nil)
	if w := *writes; len(w) != 2 || w["kusoservices"] != 1 || w["kusoenvironments"] != 1 {
		t.Errorf("writes = %v, want one service and one environment", w)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(env.Spec.SubscribedAddons, []string{"db"}) || !slices.Equal(env.Spec.EnvFromSecrets, []string{"p-db-conn"}) {
		t.Errorf("env subscribedAddons %v, envFromSecrets %v", env.Spec.SubscribedAddons, env.Spec.EnvFromSecrets)
	}
	clear(*writes)
	s.MigrateLegacySubscribedAddons(ctx, nil)
	if len(*writes) != 0 {
		t.Errorf("a second pass wrote %v", *writes)
	}
}
