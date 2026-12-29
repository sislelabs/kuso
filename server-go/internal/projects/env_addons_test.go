package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

// seedAddon seeds a project addon CR (so statefulAddonKinds / postgresConnForEnv
// can see it). Mirrors the addons-package helper but in this package's harness.
func seedAddon(project, short, kind string) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", project+"-"+short, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      project + "-" + short,
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: project},
		},
		Spec: kube.KusoAddonSpec{Project: project, Kind: kind},
	})
}

// fakeEnvAddons returns an EnvAddons func that records its call and returns the
// given clone conn-secrets, so AddEnvironment's swap logic can be asserted. The
// origin map is derived from the conventional "<base>-<scope>-conn" names —
// fine for fixtures; production gets it from EnsureEnvAddonsMapped.
func fakeEnvAddons(clones []string, got *struct {
	scope   string
	kinds   []string
	seedAll bool
	called  bool
}) func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) ([]string, map[string]string, error) {
	return func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) ([]string, map[string]string, error) {
		got.scope = envScope
		got.kinds = kinds
		got.seedAll = seedAll
		got.called = true
		byOrigin := make(map[string]string, len(clones))
		for _, c := range clones {
			byOrigin[strings.TrimSuffix(c, "-"+envScope+"-conn")+"-conn"] = c
		}
		return clones, byOrigin, nil
	}
}

// TestAddEnvironment_RescopesExplicitAddonSecretRef: a new named env must
// rewrite an explicit DATABASE_URL secretKeyRef (set on the service against the
// production addon, e.g. alpha-pg-conn) onto its OWN clone conn
// (alpha-pg-staging-conn). Without this, the explicit env entry wins over
// envFromSecrets on key collision and staging's DATABASE_URL silently resolves
// to the production database — defeating per-env isolation.
func TestAddEnvironment_RescopesExplicitAddonSecretRef(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Runtime: "dockerfile",
			Port:    3000,
			// Mirrors what SetEnv writes for `DATABASE_URL=${{ pg.DATABASE_URL }}`:
			// an explicit secretKeyRef against the PRODUCTION addon conn.
			EnvVars: []kube.KusoEnvVar{
				{Name: "SMOKE_TAG", Value: "baseline"},
				{Name: "DATABASE_URL", ValueFrom: map[string]any{
					"secretKeyRef": map[string]any{
						"name": "alpha-pg-conn",
						"key":  "DATABASE_URL",
					},
				}},
			},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedAddon("alpha", "pg", "postgres"),
	)
	s.AddonConnSecrets = func(ctx context.Context, project string) ([]string, error) {
		return []string{"alpha-pg-conn", "alpha-shared"}, nil
	}
	var got struct {
		scope   string
		kinds   []string
		seedAll bool
		called  bool
	}
	s.EnvAddons = fakeEnvAddons([]string{"alpha-pg-staging-conn"}, &got)

	env, err := s.AddEnvironment(context.Background(), "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"})
	if err != nil {
		t.Fatalf("AddEnvironment: %v", err)
	}

	var dbURL *kube.KusoEnvVar
	for i := range env.Spec.EnvVars {
		if env.Spec.EnvVars[i].Name == "DATABASE_URL" {
			dbURL = &env.Spec.EnvVars[i]
		}
	}
	if dbURL == nil {
		t.Fatalf("DATABASE_URL missing from staging env vars: %+v", env.Spec.EnvVars)
	}
	skr, ok := dbURL.ValueFrom["secretKeyRef"].(map[string]any)
	if !ok {
		t.Fatalf("DATABASE_URL lost its secretKeyRef: %+v", dbURL.ValueFrom)
	}
	if name, _ := skr["name"].(string); name != "alpha-pg-staging-conn" {
		t.Fatalf("DATABASE_URL secretKeyRef.name = %q, want alpha-pg-staging-conn (staging must not point at the production conn)", name)
	}
	if key, _ := skr["key"].(string); key != "DATABASE_URL" {
		t.Fatalf("DATABASE_URL secretKeyRef.key = %q, want DATABASE_URL (key must be preserved)", key)
	}
	// The production env's source spec must be untouched (no aliasing mutation).
	srcSvc, _ := s.GetService(context.Background(), "alpha", "web")
	for _, e := range srcSvc.Spec.EnvVars {
		if e.Name != "DATABASE_URL" {
			continue
		}
		srcSKR, _ := e.ValueFrom["secretKeyRef"].(map[string]any)
		if name, _ := srcSKR["name"].(string); name != "alpha-pg-conn" {
			t.Fatalf("source service spec was mutated: DATABASE_URL now points at %q, want alpha-pg-conn", name)
		}
	}
}

// Only refs to conns this env stopped mounting are moved. A conn that isn't
// one of the project's addon conns stays in envFromSecrets, so its explicit
// ref is left alone even if EnvAddons reports a clone for it.
func TestAddEnvironment_RescopeLeavesUndroppedConnRefs(t *testing.T) {
	t.Parallel()
	ref := map[string]any{"secretKeyRef": map[string]any{"name": "alpha-cache-conn", "key": "REDIS_URL"}}
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{
			Runtime: "dockerfile", Port: 3000,
			EnvVars: []kube.KusoEnvVar{{Name: "REDIS_URL", ValueFrom: ref}},
		}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedAddon("alpha", "pg", "postgres"),
	)
	s.AddonConnSecrets = func(ctx context.Context, project string) ([]string, error) {
		return []string{"alpha-pg-conn"}, nil
	}
	s.EnvAddons = func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) ([]string, map[string]string, error) {
		return []string{"alpha-pg-staging-conn", "alpha-cache-staging-conn"},
			map[string]string{"alpha-pg-conn": "alpha-pg-staging-conn", "alpha-cache-conn": "alpha-cache-staging-conn"}, nil
	}
	env, err := s.AddEnvironment(context.Background(), "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"})
	if err != nil {
		t.Fatalf("AddEnvironment: %v", err)
	}
	for _, e := range env.Spec.EnvVars {
		if e.Name == "REDIS_URL" {
			skr, _ := e.ValueFrom["secretKeyRef"].(map[string]any)
			if name, _ := skr["name"].(string); name != "alpha-cache-conn" {
				t.Fatalf("REDIS_URL -> %q, want alpha-cache-conn untouched", name)
			}
			return
		}
	}
	t.Fatalf("REDIS_URL missing: %+v", env.Spec.EnvVars)
}

// --seed-from was validated and then dropped: the cloner always seeded
// from production.
func TestAddEnvironment_PassesSeedFromToCloner(t *testing.T) {
	t.Parallel()
	stagingPG := seedAddon("alpha", "pg-staging", "postgres")
	stagingPG.obj.SetLabels(map[string]string{labelProject: "alpha", labelEnv: "staging"})
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Runtime: "dockerfile", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedAddon("alpha", "pg", "postgres"),
		stagingPG,
	)
	s.AddonConnSecrets = func(ctx context.Context, project string) ([]string, error) {
		return []string{"alpha-pg-conn"}, nil
	}
	var gotSeedFrom string
	s.EnvAddonsFrom = func(_ context.Context, _, _ string, _ []string, seedAll bool, seedFrom string) ([]string, map[string]string, error) {
		if !seedAll {
			t.Errorf("seedAll = false with --seed-from")
		}
		gotSeedFrom = seedFrom
		return []string{"alpha-pg-qa-conn"}, map[string]string{"alpha-pg-conn": "alpha-pg-qa-conn"}, nil
	}
	if _, err := s.AddEnvironment(context.Background(), "alpha", "web", CreateEnvRequest{Name: "qa", Branch: "qa", SeedFrom: "staging"}); err != nil {
		t.Fatalf("AddEnvironment: %v", err)
	}
	if gotSeedFrom != "staging" {
		t.Fatalf("seedFrom passed to cloner = %q, want staging", gotSeedFrom)
	}
}

// A create that fails after the env's addons were made takes them back, unless
// another environment uses them or they were there before.
func TestAddEnvironment_FailedCreateUndoesClones(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		sibling  bool
		existing bool
		keep     bool
	}{
		{name: "nobody else"},
		{name: "a sibling service got the env meanwhile", sibling: true, keep: true},
		{name: "the addon was there before", existing: true, keep: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := context.Background()
			clone := seedAddon("alpha", "pg-staging", "postgres")
			clone.obj.SetFinalizers([]string{"helm.sdk.operatorframework.io/uninstall-release"})
			clone.obj.SetLabels(map[string]string{labelProject: "alpha", labelEnv: "staging"})
			seeds := []seed{
				seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
				seedService("alpha", "web", kube.KusoServiceSpec{Runtime: "dockerfile", Port: 3000}),
				seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
				seedAddon("alpha", "pg", "postgres"),
			}
			if c.existing {
				seeds = append(seeds, clone)
			}
			s := fakeService(t, seeds...)
			s.EnvAddons = func(ctx context.Context, _, _ string, _ []string, _ bool) ([]string, map[string]string, error) {
				create := func(gvr schema.GroupVersionResource, obj *unstructured.Unstructured) {
					if _, err := s.Kube.Dynamic.Resource(gvr).Namespace("kuso").Create(ctx, obj, metav1.CreateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
				if !c.existing {
					create(kube.GVRAddons, clone.obj)
				}
				if c.sibling {
					env := seedEnv("alpha", "api", "custom", "main", "alpha-api-staging")
					env.obj.SetLabels(map[string]string{labelProject: "alpha", labelEnv: "staging"})
					create(kube.GVREnvironments, env.obj)
				}
				// Somebody took the host while the copies were made.
				taken := seedEnv("alpha", "other", "custom", "main", "alpha-other-qa")
				_ = unstructured.SetNestedField(taken.obj.Object, "x.example.com", "spec", "host")
				create(kube.GVREnvironments, taken.obj)
				return []string{"alpha-pg-staging-conn"}, map[string]string{"alpha-pg-conn": "alpha-pg-staging-conn"}, nil
			}
			_, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging", HostOverride: "x.example.com"})
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("err = %v, want a conflict", err)
			}
			left, err := s.envScopeClones(ctx, "kuso", "alpha", "staging")
			if err != nil {
				t.Fatal(err)
			}
			if (len(left) > 0) != c.keep {
				t.Errorf("clones left = %d, want kept %v", len(left), c.keep)
			}
		})
	}
}
