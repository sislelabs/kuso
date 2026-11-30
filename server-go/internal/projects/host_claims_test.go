package projects

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func seedHostedEnv(project, service, scope, name, host string, extra ...string) seed {
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: project, labelService: service, labelEnv: scope},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project:         project,
			Service:         serviceCRName(project, service),
			Kind:            scope,
			Host:            host,
			AdditionalHosts: extra,
		},
	})
}

// LIFE-02: the dashboard host (KUSO_DOMAIN) must never be claimable by an
// app env, explicitly or through a generated host.
func TestHostClaims_ControlPlaneHostReserved(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.kuso.example.com"),
		seedProject("shop", kube.KusoProjectSpec{BaseDomain: "kuso.example.com"}),
	)
	ctx := context.Background()
	if _, err := s.AddEnvDomain(ctx, "alpha", "web", "production", "KUSO.example.com", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("AddEnvDomain(control-plane host) err = %v, want ErrConflict", err)
	}
	if _, err := s.SetEnvDomains(ctx, "alpha", "web", "production", []string{"kuso.example.com"}); !errors.Is(err, ErrConflict) {
		t.Errorf("SetEnvDomains(control-plane host) err = %v, want ErrConflict", err)
	}
	// service==project with baseDomain==KUSO_DOMAIN generates the apex.
	if _, err := s.AddService(ctx, "shop", CreateServiceRequest{Name: "shop"}); !errors.Is(err, ErrConflict) {
		t.Errorf("AddService(generated host = control-plane host) err = %v, want ErrConflict", err)
	}
}

// LIFE-07: another project's env already serving a host must block the
// claim; the conflict check used to see only the caller's project.
func TestHostClaims_CrossProjectConflict(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.example.com", "app.customer.com"),
		seedProject("beta", kube.KusoProjectSpec{}),
		seedService("beta", "web", kube.KusoServiceSpec{Project: "beta"}),
		seedHostedEnv("beta", "web", "production", "beta-web-production", "web.beta.example.com"),
	)
	ctx := context.Background()
	if _, err := s.AddEnvDomain(ctx, "beta", "web", "production", "app.customer.com", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("AddEnvDomain(host of another project) err = %v, want ErrConflict", err)
	}
	if _, err := s.SetEnvDomains(ctx, "beta", "web", "production", []string{"app.customer.com"}); !errors.Is(err, ErrConflict) {
		t.Errorf("SetEnvDomains(host of another project) err = %v, want ErrConflict", err)
	}
	if _, err := s.AddDomain(ctx, "beta", "web", AddDomainRequest{Host: "app.customer.com"}); !errors.Is(err, ErrConflict) {
		t.Errorf("AddDomain(host of another project) err = %v, want ErrConflict", err)
	}
}

// Grandfathering: a host an env already holds (even one that now
// conflicts) must not block an unrelated domain edit on that env.
func TestHostClaims_ExistingHostsAreGrandfathered(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.example.com", "dup.example.com"),
		seedProject("beta", kube.KusoProjectSpec{}),
		seedService("beta", "web", kube.KusoServiceSpec{Project: "beta"}),
		seedHostedEnv("beta", "web", "production", "beta-web-production", "web.beta.example.com", "dup.example.com"),
	)
	if _, err := s.SetEnvDomains(context.Background(), "beta", "web", "production", []string{"dup.example.com", "new.beta.com"}); err != nil {
		t.Fatalf("SetEnvDomains keeping an already-held host: %v", err)
	}
}

// LIFE-06: with service==project and a baseDomain, custom env "api" of
// service "shop" generates api.shop.com — the production host of a
// sibling service "api". Two Ingresses would claim the same host.
func TestHostClaims_GeneratedHostConflict(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("shop", kube.KusoProjectSpec{BaseDomain: "shop.com"}),
		seedService("shop", "shop", kube.KusoServiceSpec{Project: "shop"}),
		seedService("shop", "api", kube.KusoServiceSpec{Project: "shop"}),
		seedHostedEnv("shop", "api", "production", "shop-api-production", "api.shop.com"),
	)
	_, err := s.AddEnvironment(context.Background(), "shop", "shop", CreateEnvRequest{Name: "api", Branch: "dev", ShareAddons: true})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("AddEnvironment(generated host taken) err = %v, want ErrConflict", err)
	}
}

// LIFE-13: env "activator" collides with the activator ExternalName shape.
func TestAddEnvironment_ActivatorNameReserved(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha"}),
	)
	for _, name := range []string{"activator", "qa-activator"} {
		if _, err := s.AddEnvironment(context.Background(), "alpha", "api", CreateEnvRequest{Name: name, Branch: "dev", ShareAddons: true}); !errors.Is(err, ErrInvalid) {
			t.Errorf("AddEnvironment(%q) err = %v, want ErrInvalid", name, err)
		}
	}
}

// LIFE-05: a baseDomain change moved only production hosts; custom envs
// and env-group clones kept serving the old domain. User-set hosts stay.
func TestUpdate_BaseDomainMovesEveryGeneratedHost(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	const old = "old.example.com"
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}, BaseDomain: old}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedService("alpha", "web-qa", kube.KusoServiceSpec{Project: "alpha"}),
		seedService("alpha", "alpha", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web."+old),
		seedHostedEnv("alpha", "web", "staging", "alpha-web-staging", "web-staging."+old),
		seedHostedEnv("alpha", "web", "demo", "alpha-web-demo", "demo.customer.org"),
		seedHostedEnv("alpha", "web-qa", "qa", "alpha-web-qa-production", "web-qa.alpha."+old),
		seedHostedEnv("alpha", "alpha", "production", "alpha-alpha-production", old),
	)
	ctx := context.Background()
	// The control-plane host (and anything outside the project's own
	// subtree of it) is refused as a baseDomain outright (SEC-4).
	control := "kuso.example.com"
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{BaseDomain: &control}); !errors.Is(err, ErrConflict) {
		t.Fatalf("Update(baseDomain = control host) err = %v, want ErrConflict", err)
	}
	newBase := "alpha.kuso.example.com"
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{BaseDomain: &newBase}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	for name, want := range map[string]string{
		"alpha-web-production":    "web.alpha.kuso.example.com",
		"alpha-web-staging":       "web-staging.alpha.kuso.example.com",
		"alpha-web-demo":          "demo.customer.org",
		"alpha-web-qa-production": "web-qa.alpha.kuso.example.com",
		"alpha-alpha-production":  "alpha.kuso.example.com",
	} {
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", name)
		if err != nil {
			t.Fatalf("get %s: %v", name, err)
		}
		if env.Spec.Host != want {
			t.Errorf("%s host = %q, want %q", name, env.Spec.Host, want)
		}
	}
}

// SEC-1: a wildcard overlaps every host under it, so it must not cover
// the dashboard, a public suffix, or another project's hosts; an exact
// host under another project's wildcard is refused the same way.
func TestHostClaims_WildcardCoverage(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	wild := typedSeed(kube.GVREnvironments, "KusoEnvironment", "gamma-web-production", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "gamma-web-production",
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "gamma", labelService: "web", labelEnv: "production"},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project:         "gamma",
			Service:         serviceCRName("gamma", "web"),
			Kind:            "production",
			Host:            "web.gamma.kuso.example.com",
			WildcardDomains: []kube.KusoWildcardDomain{{Host: "*.tenants.io", TLSSecret: "t"}},
		},
	})
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.kuso.example.com", "app.customer.com"),
		seedProject("beta", kube.KusoProjectSpec{}),
		seedService("beta", "web", kube.KusoServiceSpec{Project: "beta"}),
		seedHostedEnv("beta", "web", "production", "beta-web-production", "web.beta.kuso.example.com"),
		seedProject("gamma", kube.KusoProjectSpec{}),
		seedService("gamma", "web", kube.KusoServiceSpec{Project: "gamma"}),
		wild,
	)
	ctx := context.Background()
	refused := []struct{ host, why string }{
		{"*.example.com", "covers the dashboard host"},
		{"*.com", "single-label suffix"},
		{"*.co.uk", "public suffix"},
		{"*.customer.com", "covers another project's exact host"},
		{"*.kuso.example.com", "instance domain root"},
		{"*.alpha.kuso.example.com", "another project's subtree"},
	}
	for _, c := range refused {
		if _, err := s.AddEnvDomain(ctx, "beta", "web", "production", c.host, "tls"); err == nil {
			t.Errorf("AddEnvDomain(%q) accepted, want refusal (%s)", c.host, c.why)
		}
	}
	if _, err := s.AddEnvDomain(ctx, "beta", "web", "production", "shop.tenants.io", ""); !errors.Is(err, ErrConflict) {
		t.Errorf("exact host under another project's wildcard: err = %v, want ErrConflict", err)
	}
	if _, err := s.AddEnvDomain(ctx, "beta", "web", "production", "*.beta.kuso.example.com", "tls"); err != nil {
		t.Errorf("own-project wildcard refused: %v", err)
	}
	if _, err := s.AddEnvDomain(ctx, "gamma", "web", "production", "shop.tenants.io", ""); err != nil {
		t.Errorf("exact host under own wildcard refused: %v", err)
	}
}

// SEC-4 (2026-11-10): an exact host under the instance domain must sit in
// the claiming project's own subtree, or it squats another project's
// default names (and blocks that project's later AddService).
func TestHostClaims_InstanceDomainSubtree(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.kuso.example.com"),
		seedHostedEnv("alpha", "web", "staging", "alpha-web-staging", "web-staging.alpha.kuso.example.com"),
	)
	ctx := context.Background()
	// SEC-5: "victim-alpha" is the apex of a project named victim-alpha;
	// only a real env group of alpha may use the "<env>-alpha" shape.
	for _, h := range []string{"api.beta.kuso.example.com", "beta.kuso.example.com", "other.kuso.example.com", "staging-beta.kuso.example.com",
		"victim-alpha.kuso.example.com", "production-alpha.kuso.example.com"} {
		if _, err := s.AddEnvDomain(ctx, "alpha", "web", "production", h, ""); !errors.Is(err, ErrConflict) {
			t.Errorf("AddEnvDomain(%q) err = %v, want ErrConflict", h, err)
		}
	}
	for _, h := range []string{"api.alpha.kuso.example.com", "alpha.kuso.example.com", "staging-alpha.kuso.example.com", "app.customer.com"} {
		if _, err := s.AddEnvDomain(ctx, "alpha", "web", "production", h, ""); err != nil {
			t.Errorf("AddEnvDomain(%q) refused: %v", h, err)
		}
	}
	if _, err := s.Create(ctx, CreateProjectRequest{Name: "gamma", BaseDomain: "alpha.kuso.example.com"}); !errors.Is(err, ErrConflict) {
		t.Errorf("Create(baseDomain in another project's subtree) err = %v, want ErrConflict", err)
	}
	if _, err := s.Create(ctx, CreateProjectRequest{Name: "delta", BaseDomain: "eu.delta.kuso.example.com"}); err != nil {
		t.Errorf("Create(baseDomain in own subtree) refused: %v", err)
	}

	squat := kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production"},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Kind: "production", Host: "web.alpha.kuso.example.com", AdditionalHosts: []string{"api.beta.kuso.example.com"}}}
	if got := HostClaimProblems([]kube.KusoEnvironment{squat}); len(got) != 1 {
		t.Errorf("HostClaimProblems = %v, want the one squatted host flagged", got)
	}
}

// ISO-06: project "b" could generate or type "a-b.<KUSO_DOMAIN>", the main
// host of project "a-b", while that project wasn't serving there.
func TestHostClaims_OtherProjectsApex(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.example.com")
	ctx := context.Background()
	for _, withOwner := range []bool{true, false} {
		seeds := []seed{
			seedProject("b", kube.KusoProjectSpec{}),
			seedService("b", "b", kube.KusoServiceSpec{Project: "b"}),
			seedHostedEnv("b", "b", "production", "b-b-production", "b.kuso.example.com"),
			seedHostedEnv("b", "b", "a", "b-b-a", "other.b.kuso.example.com"),
		}
		if withOwner {
			seeds = append(seeds, seedProject("a-b", kube.KusoProjectSpec{}))
		}
		s := fakeService(t, seeds...)
		if err := s.checkHostsFree(ctx, "b", "", "a-b.kuso.example.com"); errors.Is(err, ErrConflict) != withOwner {
			t.Errorf("generated host, owner exists=%t: err = %v", withOwner, err)
		}
		if err := s.checkClaimedHostsFree(ctx, "b", "", "a-b.kuso.example.com"); errors.Is(err, ErrConflict) != withOwner {
			t.Errorf("typed host, owner exists=%t: err = %v", withOwner, err)
		}
	}
}
