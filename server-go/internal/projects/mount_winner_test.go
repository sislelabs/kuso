package projects

import (
	"context"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

func winnerFixture(t *testing.T, envFrom ...string) *Service {
	t.Helper()
	s := fakeServiceWithSecrets(t, []runtime.Object{
		resolvedSecret("p-web-secrets", map[string]string{"DATABASE_URL": "own", "TOKEN": "own"}),
		resolvedSecret("p-db-conn", map[string]string{"DATABASE_URL": "db", "DIRECT_URL": "db"}),
		resolvedSecret("p-db3-conn", map[string]string{"DATABASE_URL": "db3"}),
	},
		seedProject("p", kube.KusoProjectSpec{}), seedService("p", "web", kube.KusoServiceSpec{}),
		seedAddon("p", "db", "postgres"), seedAddon("p", "db3", "postgres"),
		withEnvFrom(seedEnv("p", "web", "production", "main", "p-web-production"), envFrom...))
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"p-db-conn", "p-db3-conn"}, nil }
	return s
}

// Every view of a variable names the Secret the pod really takes it from.
func TestEnvList_NamesTheWinner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		envFrom             []string
		value, source, from string
	}{
		{[]string{"p-db-conn", "p-db3-conn"}, "db3", addonSecretSource, "db3"},
		{[]string{"p-db3-conn", "p-db-conn"}, "db", addonSecretSource, "db"},
		{[]string{"p-db-conn", "p-web-secrets"}, "own", managedSecretSource, ""},
		{[]string{"p-web-secrets", "p-db-conn"}, "db", addonSecretSource, "db"},
	} {
		s := winnerFixture(t, tc.envFrom...)
		list := func(view string, got []EnvVar, err error, revealed bool) {
			t.Helper()
			i := slices.IndexFunc(got, func(e EnvVar) bool { return e.Name == "DATABASE_URL" })
			if err != nil || i < 0 {
				t.Fatalf("%v %s: %v %v", tc.envFrom, view, got, err)
			}
			if e := got[i]; e.Source != tc.source || e.Addon != tc.from || (revealed && e.Value != tc.value) {
				t.Errorf("%v %s: %+v, want %s from %q", tc.envFrom, view, e, tc.value, tc.from)
			}
			if slices.IndexFunc(got[i+1:], func(e EnvVar) bool { return e.Name == "DATABASE_URL" }) >= 0 {
				t.Errorf("%v %s: listed twice", tc.envFrom, view)
			}
		}
		ctx := context.Background()
		got, err := s.GetEnv(ctx, "p", "web")
		list("masked", got, err, false)
		got, err = s.GetEnvRevealed(ctx, "p", "web")
		list("revealed", got, err, true)
		got, err = s.GetEnvForEnv(ctx, "p", "web", "production", true)
		list("effective", got, err, true)
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-web-production")
		if err != nil {
			t.Fatal(err)
		}
		s.EnrichEnvWithManagedSecretKeys(ctx, "p", env)
		var rows []EnvVar
		for _, e := range env.Spec.EnvVars {
			rows = append(rows, EnvVar{Name: e.Name, Source: e.Source, Addon: e.Addon})
		}
		list("environment", rows, nil, false)
	}
}

// A service without a list is subscribed to what it mounts, so writing the
// list down (restart, subscribe) changes nothing.
func TestUnlistedSubscription_IsWhatIsMounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		mounted, want []string
	}{
		{[]string{"p-db-conn"}, []string{"db"}},
		{[]string{"p-db3-conn"}, []string{"db3"}},
		{[]string{"p-db-conn", "p-db3-conn"}, []string{"db", "db3"}},
		{nil, []string{"db"}},
	} {
		s := winnerFixture(t, tc.mounted...)
		got, err := s.ListSubscribableAddons(ctx, "p", "web")
		if err != nil || !slices.Equal(got.Subscribed, tc.want) {
			t.Errorf("mounted %v: subscribed %v, want %v (%v)", tc.mounted, got, tc.want, err)
		}
		s.MigrateLegacySubscribedAddons(ctx, nil)
		svc, err := s.GetService(ctx, "p", "web")
		if err != nil || !slices.Equal(svc.Spec.SubscribedAddons, tc.want) {
			t.Errorf("mounted %v: migrated to %v, want %v (%v)", tc.mounted, svc.Spec.SubscribedAddons, tc.want, err)
		}
		env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-web-production")
		for _, n := range tc.mounted {
			if !slices.Contains(env.Spec.EnvFromSecrets, n) {
				t.Errorf("migration dropped %s", n)
			}
		}
		if len(tc.mounted) == 1 && len(env.Spec.EnvFromSecrets) != 1 {
			t.Errorf("mounted %v: migration mounted %v", tc.mounted, env.Spec.EnvFromSecrets)
		}
	}
}

// The precondition the CLI sends is the list GET reported.
func TestSetSubscribedAddons_ExpectsWhatGetReports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := winnerFixture(t, "p-db-conn")
	if _, err := s.SetSubscribedAddons(ctx, "p", "web", []string{"db", "db3"}, []string{"db"}); err != nil {
		t.Fatal(err)
	}
}

func TestNewEnv_KeepsProductionsWinnerAndOwnsItsAddons(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := winnerFixture(t, "p-db3-conn", "p-db-conn")
	clones := map[string]string{"p-db-conn": "p-db-staging-conn", "p-db3-conn": "p-db3-staging-conn"}
	var asked []string
	s.EnvAddons = func(_ context.Context, _, env string, kinds []string, _ bool) ([]string, map[string]string, error) {
		asked = append(asked, env)
		return []string{"p-db-staging-conn", "p-db3-staging-conn"}, clones, nil
	}
	env, err := s.AddEnvironment(ctx, "p", "web", CreateEnvRequest{Name: "staging", Branch: "staging"})
	if err != nil {
		t.Fatal(err)
	}
	got := slices.DeleteFunc(slices.Clone(env.Spec.EnvFromSecrets), func(n string) bool { return !strings.HasSuffix(n, "-conn") })
	if !slices.Equal(got, []string{"p-db3-staging-conn", "p-db-staging-conn"}) {
		t.Errorf("staging's order differs from production's: %v", got)
	}
	if !addons.OwnsAddons(env.Annotations) {
		t.Error("not marked as having its own addons")
	}
	shared, err := s.AddEnvironment(ctx, "p", "web", CreateEnvRequest{Name: "qa", Branch: "qa", ShareAddons: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := shared.Spec.EnvFromSecrets; len(got) < 2 || got[0] != "p-db3-conn" || got[1] != "p-db-conn" || addons.OwnsAddons(shared.Annotations) {
		t.Errorf("shared env: %v %v", got, shared.Annotations)
	}
	asked = nil
	if _, err := s.SetSubscribedAddons(ctx, "p", "web", []string{"db", "db3"}, nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(asked, []string{"staging"}) {
		t.Errorf("subscribing must give staging, and only it, a copy: %v", asked)
	}
}
