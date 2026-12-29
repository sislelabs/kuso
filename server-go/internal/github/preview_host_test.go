package github

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// LIFE-06/LIFE-02: a new preview must not claim a host another env (any
// project) or the control plane already serves. ISO-03: nor one under
// another project's wildcard, or in its slice of the instance domain.
func TestPreviewHostClaim(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	envs := []kube.KusoEnvironment{
		{ObjectMeta: metav1.ObjectMeta{Name: "a-web-production"}, Spec: kube.KusoEnvironmentSpec{Project: "a", Host: "web-pr-3.example.com"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "b-api-production"}, Spec: kube.KusoEnvironmentSpec{Project: "b", Host: "api.b.com", AdditionalHosts: []string{"API-pr-1.example.com"}}},
		{ObjectMeta: metav1.ObjectMeta{Name: "a-web-pr-9"}, Spec: kube.KusoEnvironmentSpec{Project: "a", Host: "web-pr-9.example.com"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "b-shop-production"}, Spec: kube.KusoEnvironmentSpec{Project: "b", WildcardDomains: []kube.KusoWildcardDomain{{Host: "*.shop.com"}}}},
	}
	for host, wantTaken := range map[string]bool{
		"web-pr-3.example.com":        true,
		"api-pr-1.example.com":        true,
		"kuso.example.com":            true,
		"web-pr-1.b.kuso.example.com": true,
		"web-pr-1.kuso.example.com":   true,
		"web-pr-1.shop.com":           true,
		"web-pr-1.shop.com\"\nx: y":   true,
		"web-pr-1.a.kuso.example.com": false,
		"web-pr-9.example.com":        false, // self
		"web-pr-4.example.com":        false,
	} {
		if err := projects.CheckPreviewHost(envs, host, "a", "a-web-pr-9", false); (err != nil) != wantTaken {
			t.Errorf("CheckPreviewHost(%q) = %v, want refused %v", host, err, wantTaken)
		}
	}
	if err := projects.CheckPreviewHost(envs, "web-pr-1.kuso.example.com", "a", "a-web-pr-9", true); err != nil {
		t.Errorf("project whose baseDomain predates the rule lost its previews: %v", err)
	}
}

// ISO-03: the dispatcher applies it, also when an existing preview moves.
func TestDispatch_PreviewRefusesForeignHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	proj := seedProj("alpha", "https://github.com/example/alpha", "main", true, 5)
	d := newDispatcher(t, proj, seedSvc("alpha", "web"))
	if err := d.Dispatch(ctx, "pull_request", prBody("opened", "example/alpha", "example/alpha", "feat/x", 1)); err != nil {
		t.Fatal(err)
	}
	before, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-pr-1")
	if err != nil {
		t.Fatalf("control preview missing: %v", err)
	}
	if _, err := d.Kube.CreateKusoEnvironment(ctx, "kuso", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "beta-shop-production"},
		Spec:       kube.KusoEnvironmentSpec{Project: "beta", WildcardDomains: []kube.KusoWildcardDomain{{Host: "*.shop.com"}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Kube.UpdateKusoProjectWithRetry(ctx, "kuso", "alpha", func(p *kube.KusoProject) error {
		p.Spec.Previews.BaseDomain = "shop.com"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 2} {
		_ = d.Dispatch(ctx, "pull_request", prBody("opened", "example/alpha", "example/alpha", "feat/x", n))
	}
	after, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-pr-1")
	if err != nil || after.Spec.Host != before.Spec.Host {
		t.Errorf("existing preview moved into another project's wildcard: host %q, err %v", after.Spec.Host, err)
	}
	if envExists(d, "alpha-web-pr-2") {
		t.Error("new preview created inside another project's wildcard")
	}
}

// ISO-06: service "web" env "x-pr-1" has the CR name of service "web-x"'s
// preview for PR 1. Opening or closing that PR must leave it alone.
func TestDispatch_PreviewLeavesNamedEnvAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := newDispatcher(t,
		seedProj("alpha", "https://github.com/example/alpha", "main", true, 5),
		seedSvc("alpha", "web-x"),
	)
	if _, err := d.Kube.CreateKusoEnvironment(ctx, "kuso", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-x-pr-1", Labels: map[string]string{"kuso.sislelabs.com/project": "alpha"}},
		Spec:       kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "custom", Host: "x.example.com"},
	}); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"opened", "closed"} {
		_ = d.Dispatch(ctx, "pull_request", prBody(action, "example/alpha", "example/alpha", "feat/x", 1))
		e, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-x-pr-1")
		if err != nil {
			t.Fatalf("PR %s deleted env x-pr-1 of service web: %v", action, err)
		}
		if e.Spec.Kind != "custom" || e.Spec.Service != "alpha-web" {
			t.Fatalf("PR %s replaced env x-pr-1 of service web: %+v", action, e.Spec)
		}
	}
}
