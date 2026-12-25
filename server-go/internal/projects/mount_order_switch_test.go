package projects

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func mountSecret(name, url string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{"DATABASE_URL": []byte(url)}}
}

func podDatabase(t *testing.T, s *Service, env string) (string, []string) {
	t.Helper()
	e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", env)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, n := range e.Spec.EnvFromSecrets {
		if sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(context.Background(), n, metav1.GetOptions{}); err == nil && sec.Data["DATABASE_URL"] != nil {
			got = string(sec.Data["DATABASE_URL"])
		}
	}
	return got, e.Spec.EnvFromSecrets
}

func twoDatabasesService(t *testing.T) *Service {
	t.Helper()
	s := fakeServiceWithSecrets(t, []runtime.Object{
		mountSecret("alpha-web-secrets", "postgres://OLD-EXTERNAL"), mountSecret("alpha-db-conn", "postgres://db"), mountSecret("alpha-db17-conn", "postgres://db17"), mountSecret("alpha-testdb-conn", "postgres://testdb"),
	},
		seedAddon("alpha", "db", "postgres"), seedAddon("alpha", "db17", "postgres"), seedAddon("alpha", "testdb", "postgres"),
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, SubscribedAddons: []string{"db"}, SharedEnvKeys: []string{}}),
		// Set first, subscribed later: the addon wins, as every release until now mounted it.
		seedEnvSpec("alpha", "web", "production", "alpha-web-production", kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", EnvFromSecrets: []string{"alpha-web-secrets", "alpha-db-conn"}}),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production",
			EnvFromSecrets: []string{"alpha-web-secrets", "alpha-testdb-conn"}, Overrides: &kube.KusoEnvOverrides{Fields: []string{"subscriptions"}}}),
	)
	conns := func(context.Context, string) ([]string, error) {
		return []string{"alpha-db-conn", "alpha-db17-conn", "alpha-testdb-conn"}, nil
	}
	s.AddonConnSecrets, s.AutoMountConnSecrets = conns, conns
	return s
}

// `kuso addon upgrade db` moves the service from db to db17.
func TestSwitchAddon_KeepsTheAddonWinning(t *testing.T) {
	t.Parallel()
	s := twoDatabasesService(t)
	if _, err := s.SwitchAddon(context.Background(), "alpha", "db", "db17"); err != nil {
		t.Fatal(err)
	}
	got, from := podDatabase(t, s, "alpha-web-production")
	if got != "postgres://db17" {
		t.Errorf("production left its addon for %s: %v", got, from)
	}
}

// Both envs mount one more addon that production has too. Setting a variable
// that one publishes must not move the service's DATABASE_URL up with it.
func TestSetEnvValue_OfASharedAddonLeavesTheOwnOneAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, mounted := range []bool{true, false} {
		s := twoDatabasesService(t)
		cache := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-cache-conn", Namespace: "kuso"}, Data: map[string][]byte{"REDIS_URL": []byte("redis://cache")}}
		if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, cache, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		for env, from := range map[string][]string{
			"alpha-web-production": {"alpha-web-secrets", "alpha-db-conn", "alpha-cache-conn"},
			"alpha-web-staging":    {"alpha-web-secrets", "alpha-testdb-conn", "alpha-cache-conn"},
		} {
			if !mounted {
				from = from[1:]
			}
			if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", env, func(e *kube.KusoEnvironment) error {
				e.Spec.EnvFromSecrets = from
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.SetEnvValue(ctx, "alpha", "web", "REDIS_URL", "redis://mine"); err != nil {
			t.Fatal(err)
		}
		if got, from := podDatabase(t, s, "alpha-web-staging"); got != "postgres://testdb" {
			t.Errorf("service Secret mounted before: %v; staging left its test database for %s: %v", mounted, got, from)
		}
		if got, from := storedPodEnv(t, s, "alpha-web-staging"); got["REDIS_URL"] != "redis://mine" {
			t.Errorf("service Secret mounted before: %v; staging gets REDIS_URL=%s from %v", mounted, got["REDIS_URL"], from)
		}
	}
}

// Rotating production's DATABASE_URL on the service, with staging pinned to a test database.
func TestSetEnvValue_LeavesAnEnvOnItsOwnAddon(t *testing.T) {
	t.Parallel()
	s := twoDatabasesService(t)
	if _, err := s.SetEnvValue(context.Background(), "alpha", "web", "DATABASE_URL", "postgres://PRODUCTION"); err != nil {
		t.Fatal(err)
	}
	got, from := podDatabase(t, s, "alpha-web-staging")
	if got != "postgres://testdb" {
		t.Errorf("staging left its test database for %s: %v", got, from)
	}
}

// Staging shares production's bucket through its read-only key. The write key
// set on the service must not reach it.
func TestSetEnvValue_LeavesAnEnvOnTheReadOnlyKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, overrides := range []*kube.KusoEnvOverrides{nil, {Fields: []string{"subscriptions"}}} {
		for _, start := range [][]string{{"alpha-web-secrets", "alpha-files-readonly"}, {"alpha-files-readonly"}, {"alpha-files-readonly", "alpha-web-secrets"}} {
			s := twoDatabasesService(t)
			for name, key := range map[string]string{"alpha-files-conn": "rw", "alpha-files-readonly": "ro"} {
				sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{"S3_ACCESS_KEY": []byte(key)}}
				if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, sec, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			for env, from := range map[string][]string{
				"alpha-web-production": {"alpha-web-secrets", "alpha-files-conn"},
				"alpha-web-staging":    start,
			} {
				if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", env, func(e *kube.KusoEnvironment) error {
					e.Spec.EnvFromSecrets = from
					if env == "alpha-web-staging" {
						e.Spec.Overrides = overrides
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.SetEnvValue(ctx, "alpha", "web", "S3_ACCESS_KEY", "production-write"); err != nil {
				t.Fatal(err)
			}
			if got, from := storedPodEnv(t, s, "alpha-web-staging"); got["S3_ACCESS_KEY"] != "ro" {
				t.Errorf("override %v, mounts %v: staging gets S3_ACCESS_KEY=%s from %v", overrides != nil, start, got["S3_ACCESS_KEY"], from)
			}
			if got, from := storedPodEnv(t, s, "alpha-web-production"); got["S3_ACCESS_KEY"] != "production-write" {
				t.Errorf("override %v, mounts %v: production gets S3_ACCESS_KEY=%s from %v", overrides != nil, start, got["S3_ACCESS_KEY"], from)
			}
		}
	}
}
