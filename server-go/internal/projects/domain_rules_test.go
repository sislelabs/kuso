package projects

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

type rules = kube.KusoDomainRules

func TestNormalizeDomainRules(t *testing.T) {
	t.Parallel()
	got, err := normalizeDomainRules("shop.io", rules{Path: " /api/v1/ ", StripPath: true, Headers: map[string]string{}})
	if err != nil || !got.Equal(rules{Path: "/api/v1", StripPath: true}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err := normalizeDomainRules("shop.io", rules{Path: "/"}); err != nil || !got.IsZero() {
		t.Errorf(`path "/" = %+v, %v; want no rules`, got, err)
	}
	if got, err := normalizeDomainRules("www.shop.io", rules{RedirectTo: "Shop.IO", Headers: map[string]string{"Strict-Transport-Security": "max-age=1; includeSubDomains"}}); err != nil || got.RedirectTo != "shop.io" {
		t.Errorf("redirect = %+v, %v", got, err)
	}

	many := map[string]string{}
	for i := 0; i <= maxDomainHeaders; i++ {
		many["X-"+strings.Repeat("a", i+1)] = "v"
	}
	bad := map[string]rules{
		"relative path":        {Path: "api"},
		"rule injection":       {Path: "/a`) || Host(`victim.io"},
		"regex in path":        {Path: "/{x:.*}"},
		"query in path":        {Path: "/a?b"},
		"encoded path":         {Path: "/a%2fb"},
		"newline in path":      {Path: "/a\n/b"},
		"double slash":         {Path: "/a//b"},
		"dot-dot":              {Path: "/a/../b"},
		"dot":                  {Path: "/./b"},
		"long path":            {Path: "/" + strings.Repeat("a", maxDomainPath)},
		"acme":                 {Path: "/.well-known/acme-challenge"},
		"acme child":           {Path: "/.well-known/acme-challenge/x"},
		"acme parent":          {Path: "/.well-known"},
		"strip without path":   {StripPath: true},
		"redirect to itself":   {RedirectTo: "shop.io"},
		"redirect url":         {RedirectTo: "https://evil.io/x"},
		"redirect replacement": {RedirectTo: "a${1}.io"},
		"redirect with path":   {RedirectTo: "a.io", Path: "/x"},
		"header newline":       {Headers: map[string]string{"X-A": "a\r\nSet-Cookie: b=c"}},
		"header name newline":  {Headers: map[string]string{"X-A\nB": "a"}},
		"header name colon":    {Headers: map[string]string{"X:A": "a"}},
		"header non-ascii":     {Headers: map[string]string{"X-A": " "}},
		"header empty":         {Headers: map[string]string{"X-A": " "}},
		"set-cookie":           {Headers: map[string]string{"set-cookie": "a=b"}},
		"transfer-encoding":    {Headers: map[string]string{"Transfer-Encoding": "chunked"}},
		"kuso header":          {Headers: map[string]string{"X-Kuso-Access-ab": "1"}},
		"dup header":           {Headers: map[string]string{"X-A": "a", "x-a": "b"}},
		"too many":             {Headers: many},
	}
	for name, r := range bad {
		if _, err := normalizeDomainRules("shop.io", r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := normalizeDomainRules("*.shop.io", rules{Path: "/a"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("wildcard with rules: %v", err)
	}
	if _, err := normalizeServiceDomains([]ServiceDomain{
		{Host: "a.io", KusoDomainRules: rules{RedirectTo: "b.io"}},
		{Host: "b.io", KusoDomainRules: rules{RedirectTo: "a.io"}},
	}); !errors.Is(err, ErrInvalid) {
		t.Errorf("redirect loop: %v", err)
	}
}

func rulesFixture(t *testing.T) *Service {
	t.Helper()
	s, _ := accessFixture(t, kube.KusoEnvironmentSpec{})
	extra := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha"}),
		seedHostedEnv("alpha", "web", "production", "alpha-web-production", "web.alpha.example.com", "shop.io"),
		seedHostedEnv("alpha", "web", "staging", "alpha-web-staging", "web-staging.alpha.example.com"),
		seedHostedEnv("alpha", "api", "production", "alpha-api-production", "api.alpha.example.com"),
		seedProject("beta", kube.KusoProjectSpec{}),
		seedService("beta", "web", kube.KusoServiceSpec{Project: "beta"}),
		seedHostedEnv("beta", "web", "production", "beta-web-production", "web.beta.example.com"),
	)
	extra.Kube.Clientset = s.Kube.Clientset
	return extra
}

func envSpec(t *testing.T, s *Service, name string) kube.KusoEnvironmentSpec {
	t.Helper()
	e, err := s.Kube.GetKusoEnvironment(context.Background(), "kuso", name)
	if err != nil {
		t.Fatal(err)
	}
	return e.Spec
}

// Two services of one project may split a host by path; nobody else may
// touch it, on any path.
func TestDomainRules_PathSharingStaysInsideTheProject(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	ctx := context.Background()
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "shop.io", KusoDomainRules: rules{Path: "/api"}}); err != nil {
		t.Fatalf("same project, other path: %v", err)
	}
	if got := envSpec(t, s, "alpha-api-production"); !reflect.DeepEqual(got.AdditionalHosts, []string{"shop.io"}) ||
		!reflect.DeepEqual(got.DomainRoutes, []kube.KusoDomainRoute{{Host: "shop.io", KusoDomainRules: rules{Path: "/api"}}}) {
		t.Fatalf("env = %v %+v", got.AdditionalHosts, got.DomainRoutes)
	}

	for _, p := range []string{"", "/", "/api", "/other"} {
		for name, err := range map[string]error{
			"AddDomain":    errOf(s.AddDomain(ctx, "beta", "web", AddDomainRequest{Host: "shop.io", KusoDomainRules: rules{Path: p}})),
			"PutEnvDomain": errOf(s.PutEnvDomain(ctx, "beta", "web", "production", EnvDomain{Host: "shop.io", Rules: &rules{Path: p}})),
			"PatchService": errOf(s.PatchService(ctx, "beta", "web", PatchServiceRequest{Domains: &[]ServiceDomain{{Host: "shop.io", KusoDomainRules: rules{Path: p}}}})),
		} {
			if !errors.Is(err, ErrConflict) {
				t.Errorf("%s from another project at path %q: %v, want ErrConflict", name, p, err)
			}
		}
	}
	// Same path, or the root web already serves, conflicts inside the
	// project too, and so does widening an existing claim onto them.
	for _, p := range []string{"", "/api"} {
		if _, err := s.PutEnvDomain(ctx, "alpha", "web", "staging", EnvDomain{Host: "shop.io", Rules: &rules{Path: p}}); !errors.Is(err, ErrConflict) {
			t.Errorf("duplicate claim of shop.io%s: %v, want ErrConflict", p, err)
		}
	}
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "shop.io", Replace: true}); !errors.Is(err, ErrConflict) {
		t.Errorf("widening /api to the whole host: %v, want ErrConflict", err)
	}
	if _, err := s.PatchService(ctx, "alpha", "api", PatchServiceRequest{Domains: &[]ServiceDomain{{Host: "shop.io"}}}); !errors.Is(err, ErrConflict) {
		t.Errorf("PATCH widening /api to the whole host: %v, want ErrConflict", err)
	}
	if got := envSpec(t, s, "alpha-api-production").DomainRoutes; len(got) != 1 || got[0].Path != "/api" {
		t.Errorf("a refused write changed the route: %+v", got)
	}
}

func errOf[T any](_ T, err error) error { return err }

func TestDomainRules_LifecycleOnService(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	ctx := context.Background()
	want := rules{Path: "/v1", StripPath: true, Headers: map[string]string{"X-A": "b"}}
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "x.io", KusoDomainRules: want}); err != nil {
		t.Fatal(err)
	}
	// A bare re-add is still a duplicate and must not clear the rules.
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "x.io"}); !errors.Is(err, ErrConflict) {
		t.Errorf("bare re-add: %v, want ErrConflict", err)
	}
	if _, err := s.AddEnvDomain(ctx, "alpha", "api", "production", "x.io", ""); err != nil {
		t.Fatal(err)
	}
	if got := envSpec(t, s, "alpha-api-production").DomainRoutes; len(got) != 1 || !got[0].Equal(want) {
		t.Fatalf("routes after re-add = %+v", got)
	}
	// The bulk host list keeps the rules of hosts it keeps.
	if _, err := s.SetEnvDomains(ctx, "alpha", "api", "production", []string{"y.io", "x.io"}); err != nil {
		t.Fatal(err)
	}
	if got := envSpec(t, s, "alpha-api-production").DomainRoutes; len(got) != 1 || !got[0].Equal(want) {
		t.Fatalf("routes after bulk set = %+v", got)
	}
	if _, err := s.SetEnvDomains(ctx, "alpha", "api", "production", []string{"y.io"}); err != nil {
		t.Fatal(err)
	}
	if got := envSpec(t, s, "alpha-api-production").DomainRoutes; got != nil {
		t.Fatalf("routes after dropping the host = %+v", got)
	}

	// PATCH mirrors a rules-only change and clears it again.
	for _, r := range []rules{{Path: "/v2"}, {}} {
		if _, err := s.PatchService(ctx, "alpha", "api", PatchServiceRequest{Domains: &[]ServiceDomain{{Host: "x.io", KusoDomainRules: r}}}); err != nil {
			t.Fatal(err)
		}
		e := envSpec(t, s, "alpha-api-production")
		if got := routeOf(&kube.KusoEnvironment{Spec: e}, "x.io"); !got.Equal(r) {
			t.Errorf("after PATCH %+v env has %+v", r, got)
		}
	}
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "x.io", KusoDomainRules: want}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveDomain(ctx, "alpha", "api", "x.io"); err != nil {
		t.Fatal(err)
	}
	if got := envSpec(t, s, "alpha-api-production").DomainRoutes; got != nil {
		t.Errorf("routes after remove = %+v", got)
	}
}

func TestDomainRules_PrimaryHost(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	ctx := context.Background()
	put := func(r rules) error {
		return errOf(s.PutEnvDomain(ctx, "alpha", "web", "production", EnvDomain{Host: "web.alpha.example.com", Rules: &r}))
	}
	if err := put(rules{Path: "/x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("path on the env's own host: %v, want ErrInvalid", err)
	}
	if err := put(rules{RedirectTo: "shop.io"}); err != nil {
		t.Fatal(err)
	}
	got := envSpec(t, s, "alpha-web-production")
	if !reflect.DeepEqual(got.AdditionalHosts, []string{"shop.io"}) || len(got.DomainRoutes) != 1 {
		t.Errorf("env = %v %+v", got.AdditionalHosts, got.DomainRoutes)
	}
}

// Rules that need a Middleware are refused when the instance renders none;
// a plain path is not.
func TestDomainRules_NeedMiddlewares(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	s.Kube.Clientset = nil
	ctx := context.Background()
	for _, r := range []rules{{Path: "/a", StripPath: true}, {RedirectTo: "y.io"}, {Headers: map[string]string{"X-A": "b"}}} {
		if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "x.io", KusoDomainRules: r}); !errors.Is(err, ErrConflict) {
			t.Errorf("%+v without middlewares: %v, want ErrConflict", r, err)
		}
	}
	if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "x.io", KusoDomainRules: rules{Path: "/a"}}); err != nil {
		t.Errorf("plain path: %v", err)
	}
}

func TestDomainRules_SeededOnCreateAndDroppedFromClones(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	svc, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{
		Name: "extra", Runtime: "image", Port: 80, Image: &ServiceImageSpec{Repository: "x", Tag: "y"},
		Domains: []ServiceDomain{{Host: "shop.io", KusoDomainRules: rules{Path: "/new", Headers: map[string]string{"X-A": "b"}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := envSpec(t, s, "alpha-extra-production").DomainRoutes; len(got) != 1 || got[0].Path != "/new" || got[0].Headers["X-A"] != "b" {
		t.Errorf("production env routes = %+v", got)
	}
	if clone := cloneServiceSpec(svc.Spec, "alpha", "staging"); clone.Domains != nil {
		t.Errorf("clone kept domains %+v", clone.Domains)
	}
}

func TestDomainRules_RevertRestoresRules(t *testing.T) {
	t.Parallel()
	s := rulesFixture(t)
	got := captureRevisions(s)
	ctx := aliceCtx()
	put := func(r rules) {
		t.Helper()
		if _, err := s.PutEnvDomain(ctx, "alpha", "web", "staging", EnvDomain{Host: "s.io", Rules: &r}); err != nil {
			t.Fatal(err)
		}
	}
	put(rules{Path: "/a"})
	put(rules{Path: "/b"})
	if len(*got) != 2 {
		t.Fatalf("a rules change recorded no revision: %+v", *got)
	}
	if err := s.RevertEnvironmentSnapshot(ctx, "alpha", (*got)[0].name, (*got)[0].snapshot); err != nil {
		t.Fatal(err)
	}
	if r := envSpec(t, s, "alpha-web-staging").DomainRoutes; len(r) != 1 || r[0].Path != "/a" {
		t.Errorf("env routes after revert = %+v", r)
	}

	for _, p := range []string{"/a", "/b"} {
		if _, err := s.AddDomain(ctx, "alpha", "api", AddDomainRequest{Host: "svc.io", KusoDomainRules: rules{Path: p}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range *got {
		if r.kind == "service" {
			if err := s.RevertServiceSnapshot(ctx, "alpha", "api", r.snapshot); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	if r := envSpec(t, s, "alpha-api-production").DomainRoutes; len(r) != 1 || r[0].Path != "/a" {
		t.Errorf("service routes after revert = %+v", r)
	}
}

func TestPublicDomainSkipsRedirectsAndPaths(t *testing.T) {
	t.Parallel()
	ds := []kube.KusoDomain{
		{Host: "www.io", KusoDomainRules: rules{RedirectTo: "a.io"}},
		{Host: "p.io", KusoDomainRules: rules{Path: "/p"}},
		{Host: "a.io"},
	}
	if d, ok := kube.PublicDomain(ds); !ok || d.Host != "a.io" {
		t.Errorf("got %+v", d)
	}
	if d, ok := kube.PublicDomain(ds[:2]); !ok || d.Host != "p.io" {
		t.Errorf("got %+v", d)
	}
	if _, ok := kube.PublicDomain(ds[:1]); ok {
		t.Error("a redirect is not a public host")
	}
}
