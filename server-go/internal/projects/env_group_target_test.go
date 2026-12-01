package projects

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
	"kuso/server/internal/secrets"
)

// `web --env staging` of an env group is the service web-staging, for every
// write as much as for every read.
func TestNamedEnvWrites_ReachTheGroupsCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const cr = "p-web-staging-production"
	s := fakeServiceWithSecrets(t, []runtime.Object{}, seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{}), seedEnv("p", "web", "production", "main", "p-web-production"),
		seedGroupService("p", "web-staging", "staging", "p-web"), seedGroupEnv("p", "web-staging", "staging", "staging.example.com"))
	env := func() *kube.KusoEnvironment {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", cr)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}

	if _, err := s.SetEnvScopedVar(ctx, "p", "web", "staging", "A", SetEnvVarRequest{Value: "1"}); err != nil {
		t.Fatal(err)
	}
	if e := env(); len(e.Spec.EnvVars) != 1 || e.Spec.EnvVars[0].Value != "1" {
		t.Errorf("set: %+v", e.Spec.EnvVars)
	}
	if got, err := s.GetEnvScoped(ctx, "p", "web", "staging", true); err != nil || len(got) != 1 {
		t.Errorf("list: %v %v", got, err)
	}
	if _, err := s.UnsetEnvScopedVar(ctx, "p", "web", "staging", "A"); err != nil {
		t.Fatal(err)
	}
	if e := env(); len(e.Spec.EnvVars) != 0 {
		t.Errorf("unset: %+v", e.Spec.EnvVars)
	}
	if _, err := s.PutEnvDomain(ctx, "p", "web", "staging", EnvDomain{Host: "a.example.com"}); err != nil {
		t.Fatal(err)
	}
	if e := env(); len(e.Spec.AdditionalHosts) != 1 {
		t.Errorf("domain add: %v", e.Spec.AdditionalHosts)
	}
	if _, err := s.RemoveEnvDomain(ctx, "p", "web", "staging", "a.example.com"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetEnvDomains(ctx, "p", "web", "staging", []string{"b.example.com"}); err != nil {
		t.Fatal(err)
	}
	if e := env(); len(e.Spec.AdditionalHosts) != 1 || e.Spec.AdditionalHosts[0] != "b.example.com" {
		t.Errorf("domain set: %v", e.Spec.AdditionalHosts)
	}

	sec := secrets.New(s.Kube, "kuso")
	if err := sec.SetKeyOpts(ctx, "p", "web", "staging", "TOKEN", "x", secrets.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := getSecret(t, s, "kuso", "p-web-staging-staging-secrets"); string(got.Data["TOKEN"]) != "x" {
		t.Errorf("secret %v", got.Data)
	}
	if keys, err := sec.ListKeys(ctx, "p", "web", "staging"); err != nil || len(keys) != 1 {
		t.Errorf("secret list: %v %v", keys, err)
	}
	if targets, err := sec.ScopeTargets(ctx, "p", "web", "staging", "TOKEN"); err != nil || len(targets) != 1 || targets[0] != "staging" {
		t.Errorf("a token limited to staging must be allowed: %v %v", targets, err)
	}
	if err := sec.UnsetKey(ctx, "p", "web", "staging", "TOKEN"); err != nil {
		t.Fatal(err)
	}
	prod, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-web-production")
	if err != nil || len(prod.Spec.EnvVars)+len(prod.Spec.AdditionalHosts)+len(prod.Spec.EnvFromSecrets) != 0 {
		t.Errorf("production changed: %+v %v", prod.Spec, err)
	}
}
