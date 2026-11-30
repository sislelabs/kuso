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
	), "p-web-secrets", "p-web-staging-secrets", "p-db-staging-conn")
	_ = unstructured.SetNestedSlice(staging.obj.Object, []any{"PINNED"}, "spec", "envOverrides")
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
	if r := st["SHARED"]; r.EnvOnly || r.Value != "all" {
		t.Errorf("SHARED: %+v", r)
	}
	if r := st["ONLY"]; r.Source != envSecretSource || r.Value != "s" {
		t.Errorf("ONLY: %+v", r)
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
	if _, ok := prod["ONLY"]; ok {
		t.Error("production lists staging's key")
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
