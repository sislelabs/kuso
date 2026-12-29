package projects

import (
	"context"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/kube"
)

func migratedFixture(t *testing.T) *Service {
	t.Helper()
	own := []string{"alpha-web-staging-secrets", "alpha-web-staging-staging-secrets"}
	return fakeServiceWithSecrets(t, []runtime.Object{
		resolvedSecret("alpha-web-secrets", map[string]string{"STRIPE": "sk_live", "DEBUG": "0", "PROD_ONLY": "x"}),
		resolvedSecret(own[0], map[string]string{"STRIPE": "sk_live", "DEBUG": "1"}),
		resolvedSecret(own[1], map[string]string{"EXTRA": "e"}),
	},
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080}),
		withEnvFrom(seedEnv("alpha", "web", "production", "main", "alpha-web-production"), "alpha-web-secrets"),
		seedMigratedEnv("alpha", "web", "staging", own),
	)
}

// R1, reading: production's values must not show through a staging env that
// holds its own copy, to a caller who may only read staging.
func TestMigratedEnvReadsOnlyItsOwnSecrets(t *testing.T) {
	ctx := context.Background()
	s := migratedFixture(t)
	got, err := s.ResolveEnv(ctx, "alpha", "web", "staging", &ResolveLimit{Own: true})
	if err != nil {
		t.Fatal(err)
	}
	vals := map[string]string{}
	for _, v := range got.Vars {
		vals[v.Name] = v.Value
	}
	if vals["DEBUG"] != "1" || vals["EXTRA"] != "e" {
		t.Errorf("staging's own values = %v", vals)
	}
	if _, leaked := vals["STRIPE"]; leaked || !slices.Contains(got.Withheld, "STRIPE") {
		t.Errorf("production's value read through staging's copy: %v, withheld %v", vals, got.Withheld)
	}
	list, err := s.GetEnvForEnv(ctx, "alpha", "web", "staging", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		if v.Name == "PROD_ONLY" {
			t.Errorf("staging lists a key only production has: %+v", v)
		}
	}
}

// An image nobody ran in production may not run where production's secret
// values are.
func TestMigratedEnvWithProductionValuesCountsAsSharing(t *testing.T) {
	ctx := context.Background()
	s := migratedFixture(t)
	prod, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	stg, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging-production")
	if held, err := s.runsWithProductionSecrets(ctx, "alpha", stg, prod); err != nil || !held {
		t.Errorf("holds STRIPE from production: shares = %v, %v", held, err)
	}
	sec := getSecret(t, s, "kuso", "alpha-web-staging-secrets")
	sec.Data["STRIPE"] = []byte("sk_test")
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if held, err := s.runsWithProductionSecrets(ctx, "alpha", stg, prod); err != nil || held {
		t.Errorf("own values only: shares = %v, %v", held, err)
	}
}

func TestMigratedEnvDeleteTakesItsOwnSecretsOnly(t *testing.T) {
	ctx := context.Background()
	s := migratedFixture(t)
	if err := s.SetServiceBranchInEnv(ctx, "alpha", "staging", "web", "next"); err != nil {
		t.Fatal(err)
	}
	if e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging-production"); e.Spec.Branch != "next" {
		t.Errorf("staging's branch = %q", e.Spec.Branch)
	}
	if err := s.DeleteEnvironment(ctx, "alpha", "alpha-web-staging-production"); err != nil {
		t.Fatal(err)
	}
	for name, gone := range map[string]bool{"alpha-web-secrets": false, "alpha-web-staging-secrets": true, "alpha-web-staging-staging-secrets": true} {
		_, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) != gone {
			t.Errorf("%s: %v, want gone=%v", name, err, gone)
		}
	}
	if _, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); err != nil {
		t.Errorf("production env: %v", err)
	}
}
