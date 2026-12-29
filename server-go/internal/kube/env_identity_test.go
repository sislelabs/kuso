package kube

import (
	"context"
	"errors"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// legacyManagedSecrets is the composition addons.refreshEnvSecrets used
// before EnvManagedSecrets existed, kept verbatim so the default list is
// proven unchanged for every env shape that exists today.
func legacyManagedSecrets(project string, live *KusoEnvironment) []string {
	var perEnv []string
	svc := live.Labels[LabelService]
	if svc != "" {
		if !IsPreviewEnv(live) {
			perEnv = append(perEnv, ServiceSecretName(project, svc))
		}
		if envName := live.Labels[LabelEnv]; envName != "" {
			perEnv = append(perEnv, EnvScopeSecretName(project, svc, envName))
			if legacy := EnvSecretName(project, svc, envName); slices.Contains(live.Spec.EnvFromSecrets, legacy) {
				perEnv = append(perEnv, legacy)
			}
		}
	}
	return perEnv
}

func identityEnv(name, svcLabel, envLabel, kind string, from ...string) *KusoEnvironment {
	l := map[string]string{LabelProject: "p"}
	if svcLabel != "" {
		l[LabelService] = svcLabel
	}
	if envLabel != "" {
		l[LabelEnv] = envLabel
	}
	return &KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: l},
		Spec:       KusoEnvironmentSpec{Project: "p", Service: "p-web", Kind: kind, EnvFromSecrets: from},
	}
}

func fakeEnvClient(t *testing.T, envs ...*KusoEnvironment) *Client {
	t.Helper()
	var seeds []seedObj
	for _, e := range envs {
		e.Namespace = "kuso"
		u, err := toUnstructured(e, GVREnvironments, "KusoEnvironment")
		if err != nil {
			t.Fatal(err)
		}
		seeds = append(seeds, seedObj{gvr: GVREnvironments, obj: u})
	}
	return fakeClient(t, seeds...)
}

func TestEnvManagedSecrets_DefaultMatchesLegacyComposition(t *testing.T) {
	t.Parallel()
	cases := map[string]*KusoEnvironment{
		"production":         identityEnv("p-web-production", "web", "production", "production"),
		"named env":          identityEnv("p-web-staging", "web", "staging", "custom"),
		"env-group copy":     identityEnv("p-web-staging-production", "web-staging", "staging", "production"),
		"preview":            identityEnv("p-web-pr-7", "web", "preview-pr-7", "preview"),
		"preview legacy-set": identityEnv("p-web-pr-7", "web", "preview-pr-7", "preview", "p-web-preview-pr-7-secrets"),
		"unlabelled":         identityEnv("p-web-production", "", "", "production"),
		"no env label":       identityEnv("p-web-production", "web", "", "production"),
	}
	for name, e := range cases {
		got, want := EnvManagedSecrets("p", e), legacyManagedSecrets("p", e)
		if !slices.Equal(got, want) {
			t.Errorf("%s: EnvManagedSecrets = %v, legacy composition = %v", name, got, want)
		}
	}
}

// A migrated staging env carries the base service's label but keeps the
// copy's Secrets; only the annotation may decide that, never the label.
func TestEnvManagedSecrets_AnnotationIsTheList(t *testing.T) {
	t.Parallel()
	e := identityEnv("p-web-staging-production", "web", "staging", "custom")
	e.Annotations = map[string]string{AnnManagedSecrets: "p-web-staging-secrets, p-web-staging-staging-secrets,,p-web-staging-secrets"}
	got := EnvManagedSecrets("p", e)
	want := []string{"p-web-staging-secrets", "p-web-staging-staging-secrets"}
	if !slices.Equal(got, want) {
		t.Fatalf("EnvManagedSecrets = %v, want %v", got, want)
	}
	if EnvMountsManagedSecret("p", e, "p-web-secrets") {
		t.Fatal("a migrated staging env must not be handed production's service Secret")
	}
	empty := identityEnv("x", "web", "staging", "custom")
	empty.Annotations = map[string]string{AnnManagedSecrets: ""}
	if got := EnvManagedSecrets("p", empty); len(got) != 0 {
		t.Fatalf("empty annotation = mount none, got %v", got)
	}
}

func TestFindServiceEnv_ByLabelNotName(t *testing.T) {
	t.Parallel()
	envs := []KusoEnvironment{
		*identityEnv("p-web-staging-production", "web", "staging", "custom"),
		*identityEnv("p-web-production", "web", "production", "production"),
	}
	envs[0].Spec.Service = "p-web"
	if got := FindServiceEnv(envs, "p", "p-web", "production"); got == nil || got.Name != "p-web-production" {
		t.Fatalf("production = %v, want p-web-production (a -production name suffix is not production)", got)
	}
	if got := FindServiceEnv(envs, "p", "p-web", "staging"); got == nil || got.Name != "p-web-staging-production" {
		t.Fatalf("staging = %v", got)
	}
	if got := FindServiceEnv(envs, "q", "p-web", "staging"); got != nil {
		t.Fatalf("another project's env matched: %v", got.Name)
	}
}

func TestCronSourceEnv_FollowsEnvScope(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	prod := identityEnv("p-web-production", "web", "production", "production")
	stg := identityEnv("p-web-staging-production", "web", "staging", "custom")
	copyEnv := identityEnv("p-web-qa-production", "web-qa", "qa", "production")
	copyEnv.Spec.Service = "p-web-qa"
	c := fakeEnvClient(t, prod, stg, copyEnv)

	cases := []struct {
		cron KusoCronSpec
		want string
	}{
		{KusoCronSpec{Project: "p", Service: "p-web", EnvScope: "production"}, "p-web-production"},
		{KusoCronSpec{Project: "p", Service: "p-web", EnvScope: "staging"}, "p-web-staging-production"},
		{KusoCronSpec{Project: "p", Service: "p-web"}, "p-web-production"},
		// Legacy copy cron, as cloneServiceCron makes it today.
		{KusoCronSpec{Project: "p", Service: "p-web-qa", EnvScope: "qa"}, "p-web-qa-production"},
		// Copy cron from before envScope: still its copy's only env.
		{KusoCronSpec{Project: "p", Service: "p-web-qa"}, "p-web-qa-production"},
	}
	for _, tc := range cases {
		got, err := c.CronSourceEnv(ctx, "kuso", "p", &KusoCron{Spec: tc.cron})
		if err != nil {
			t.Fatalf("%+v: %v", tc.cron, err)
		}
		if got.Name != tc.want {
			t.Errorf("%+v: followed %s, want %s", tc.cron, got.Name, tc.want)
		}
	}
	if _, err := c.CronSourceEnv(ctx, "kuso", "p", &KusoCron{Spec: KusoCronSpec{Project: "p", Service: "p-web", EnvScope: "demo"}}); !errors.Is(err, ErrEnvNotFound) {
		t.Fatalf("missing scope: err = %v, want ErrEnvNotFound (never a fallback to production)", err)
	}
}

func TestIsProductionEnv(t *testing.T) {
	t.Parallel()
	env := func(name, kind, label string) *KusoEnvironment {
		e := &KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: name}}
		e.Spec.Kind = kind
		if label != "" {
			e.Labels = map[string]string{LabelEnv: label}
		}
		return e
	}
	for _, c := range []struct {
		name string
		env  *KusoEnvironment
		want bool
	}{
		{"production", env("shop-web-production", "production", "production"), true},
		{"env-group clone keeps kind=production", env("shop-web-verify-production", "production", "verify"), false},
		{"no kind, no label", env("shop-web-production", "", ""), true},
		{"custom env whose name ends in -production", env("shop-web-pre-production", "custom", ""), false},
		{"unlabelled preview", env("shop-web-pr-4", "preview", ""), false},
	} {
		if got := IsProductionEnv(c.env); got != c.want {
			t.Errorf("%s: IsProductionEnv = %v, want %v", c.name, got, c.want)
		}
	}
}
