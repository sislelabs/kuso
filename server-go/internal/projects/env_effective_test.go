package projects

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func effectiveRows(t *testing.T, s *Service, env string) map[string]EnvVar {
	t.Helper()
	got, err := s.GetEnvForEnv(context.Background(), "p", "web", env, true)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]EnvVar{}
	for _, v := range got {
		if _, dup := out[v.Name]; dup {
			t.Errorf("%s listed twice", v.Name)
		}
		out[v.Name] = v
	}
	return out
}

func effectiveFixture(t *testing.T) *Service {
	t.Helper()
	prod := withEnvFrom(seedEnvWithVars("p", "web", "production", "main", "p-web-production",
		secretRefVar("DIRECT_URL", "p-db-conn", "DIRECT_URL"),
		kube.KusoEnvVar{Name: "API", Value: "http://p-api-production.kuso.svc.cluster.local:8080"},
		kube.KusoEnvVar{Name: "PINNED", Value: "shared"},
	), "p-web-secrets", "p-db-conn")
	staging := withEnvFrom(seedEnvWithVars("p", "web", "staging", "dev", "p-web-staging",
		secretRefVar("DIRECT_URL", "p-db-staging-conn", "DIRECT_URL"),
		kube.KusoEnvVar{Name: "API", Value: "http://p-api-staging.kuso.svc.cluster.local:8080"},
		kube.KusoEnvVar{Name: "PINNED", Value: "staging"},
		kube.KusoEnvVar{Name: "STAGING_ONLY", Value: "plain"},
	), "p-web-secrets", "p-web-staging-secrets", "p-db-staging-conn")
	_ = unstructured.SetNestedSlice(staging.obj.Object, []any{"PINNED", "STAGING_ONLY"}, "spec", "envOverrides")
	return fakeServiceWithSecrets(t, []runtime.Object{
		resolvedSecret("p-web-secrets", map[string]string{"SHARED": "all", "TOKEN": "prod-token"}),
		resolvedSecret("p-web-staging-secrets", map[string]string{"TOKEN": "staging-token", "ONLY": "s"}),
		resolvedSecret("p-db-conn", map[string]string{"DATABASE_URL": "postgres://p-db/prod", "DIRECT_URL": "postgres://p-db/direct"}),
		resolvedSecret("p-db-staging-conn", map[string]string{"DATABASE_URL": "postgres://p-db-staging/x", "DIRECT_URL": "postgres://p-db-staging/direct"}),
	},
		seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{
			secretRefVar("DIRECT_URL", "p-db-conn", "DIRECT_URL"),
			{Name: "API", Value: "http://p-api-production.kuso.svc.cluster.local:8080"},
			{Name: "PINNED", Value: "shared"},
		}}),
		seedAddon("p", "db", "postgres"), seedAddon("p", "db-staging", "postgres"),
		prod, staging,
	)
}

func TestGetEnvForEnv_StagingNeverReadsProduction(t *testing.T) {
	t.Parallel()
	s := effectiveFixture(t)
	st := effectiveRows(t, s, "staging")
	if r := st["DATABASE_URL"]; r.Addon != "db-staging" || r.Value != "postgres://p-db-staging/x" {
		t.Errorf("DATABASE_URL: %+v", r)
	}
	if r := st["DIRECT_URL"]; r.EnvRef != "db-staging.DIRECT_URL" || r.Value != "postgres://p-db-staging/direct" {
		t.Errorf("DIRECT_URL: %+v", r)
	}
	if r := st["API"]; r.EnvValue != "http://p-api-staging.kuso.svc.cluster.local:8080" {
		t.Errorf("API: %+v", r)
	}
	for _, name := range []string{"PINNED", "TOKEN"} {
		if r := st[name]; !r.EnvOnly || r.Value != "" {
			t.Errorf("%s must be marked and carry no shared value: %+v", name, r)
		}
	}
	if r := st["SHARED"]; r.EnvOnly || r.Value != "all" || r.NoServiceValue {
		t.Errorf("SHARED: %+v", r)
	}
	if r := st["ONLY"]; r.Source != envSecretSource || r.Value != "s" || !r.NoServiceValue {
		t.Errorf("ONLY: %+v", r)
	}
	// The env's own plain values show, beside a service value or alone.
	if r := st["PINNED"]; r.EnvValue != "staging" {
		t.Errorf("PINNED: %+v, want staging's own value", r)
	}
	if r := st["STAGING_ONLY"]; !r.EnvOnly || r.Value != "plain" || !r.NoServiceValue {
		t.Errorf("STAGING_ONLY: %+v", r)
	}
	for name, r := range st {
		for _, v := range []string{r.Value, r.EnvValue} {
			if v == "postgres://p-db/prod" || v == "postgres://p-db/direct" || v == "prod-token" {
				t.Errorf("%s carries production's value %q", name, v)
			}
		}
	}
	prod := effectiveRows(t, s, "production")
	if r := prod["DATABASE_URL"]; r.Addon != "db" || r.Value != "postgres://p-db/prod" {
		t.Errorf("production DATABASE_URL: %+v", r)
	}
	for _, k := range []string{"ONLY", "STAGING_ONLY"} {
		if _, ok := prod[k]; ok {
			t.Errorf("production lists staging's %s", k)
		}
	}
}

func TestGetEnvForEnv_MaskedCarriesNoSecret(t *testing.T) {
	t.Parallel()
	got, err := effectiveFixture(t).GetEnvForEnv(context.Background(), "p", "web", "staging", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got {
		if (r.Source != "" || r.ValueFrom != nil) && r.Value != "" {
			t.Errorf("%s: unrevealed read carries %q", r.Name, r.Value)
		}
	}
}

func TestGetEnvForEnv_UnknownEnv(t *testing.T) {
	t.Parallel()
	if _, err := effectiveFixture(t).GetEnvForEnv(context.Background(), "p", "web", "nope", true); err == nil {
		t.Error("want not found, not production's list")
	}
}

// A whole-project copy's service values are its environment's own, so the
// copy's one env shows them; only a base service's production values are
// withheld from its other environments.
func TestGetEnvForEnv_CopyShowsItsOwnSharedValue(t *testing.T) {
	t.Parallel()
	svc := seedService("p", "web-staging", kube.KusoServiceSpec{EnvVars: []kube.KusoEnvVar{{Name: "PINNED", Value: "copy-shared"}}})
	svc.obj.SetLabels(map[string]string{labelProject: "p", labelService: "web-staging", labelEnv: "staging"})
	env := seedEnvWithVars("p", "web-staging", "staging", "main", "p-web-staging-production", kube.KusoEnvVar{Name: "PINNED", Value: "pinned"})
	_ = unstructured.SetNestedSlice(env.obj.Object, []any{"PINNED"}, "spec", "envOverrides")
	s := fakeServiceWithSecrets(t, nil, seedProject("p", kube.KusoProjectSpec{}), svc, env)
	for _, addressed := range []struct{ service, env string }{{"web-staging", "staging"}, {"web-staging", "production"}, {"web", "staging"}} {
		got, err := s.GetEnvForEnv(context.Background(), "p", addressed.service, addressed.env, true)
		if err != nil {
			t.Fatalf("%v: %v", addressed, err)
		}
		if len(got) != 1 || !got[0].EnvOnly || got[0].Value != "copy-shared" {
			t.Errorf("%v: %+v, want PINNED marked with the copy's shared value", addressed, got)
		}
	}
}

// A shared variable reaches the pod as an entry of its own, which beats the
// mounted conn: the list credited it to the addon connected last.
func TestGetEnvForEnv_SharedVariableIsNotAnAddons(t *testing.T) {
	t.Parallel()
	prod := withEnvFrom(seedEnvWithVars("p", "web", "production", "main", "p-web-production"), "p-shared", "p-web-secrets")
	s := fakeServiceWithSecrets(t, []runtime.Object{
		resolvedSecret("p-shared", map[string]string{"DATABASE_URL": "postgres://elsewhere/prod"}),
		resolvedSecret("p-pg-conn", map[string]string{"DATABASE_URL": "postgres://p-pg/new", "POSTGRES_HOST": "p-pg"}),
	},
		seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{SubscribedAddons: []string{}}),
		seedAddon("p", "pg", "postgres"), prod)
	s.AddonConnSecrets = func(context.Context, string) ([]string, error) { return []string{"p-pg-conn"}, nil }
	if _, err := s.SetSubscribedAddons(context.Background(), "p", "web", []string{"pg"}, nil); err != nil {
		t.Fatal(err)
	}
	rows := effectiveRows(t, s, "production")
	if r, ok := rows["DATABASE_URL"]; ok && r.Addon != "" {
		t.Errorf("DATABASE_URL: %+v, but the pod reads p-shared", r)
	}
	if r := rows["POSTGRES_HOST"]; r.Addon != "pg" {
		t.Errorf("POSTGRES_HOST: %+v, want pg's", r)
	}
}
