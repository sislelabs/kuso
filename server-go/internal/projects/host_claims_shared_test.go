package projects

import (
	"errors"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

func envsByHost(t *testing.T, s *Service) map[string][]string {
	t.Helper()
	envs, err := s.Kube.ListKusoEnvironments(t.Context(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for i := range envs {
		for _, h := range servedHosts(&envs[i]) {
			out[h] = append(out[h], envs[i].Name)
		}
	}
	return out
}

func requireOneEnvPerHost(t *testing.T, s *Service) {
	t.Helper()
	for host, envs := range envsByHost(t, s) {
		if len(envs) > 1 {
			t.Errorf("%s is served by %v", host, envs)
		}
	}
}

// A rename is refused the host a new service of that name is refused, in the
// project and across projects.
func TestRenameService_RefusesAHostAnotherEnvServes(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.test")
	ctx := t.Context()
	web := CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 3000}
	site := CreateServiceRequest{Name: "site", Runtime: "dockerfile", Port: 3000}
	for name, seed := range map[string]func(t *testing.T) *Service{
		"same project": func(t *testing.T) *Service {
			s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "acme.com"}))
			if _, err := s.AddService(ctx, "alpha", site); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AddEnvDomain(ctx, "alpha", "site", "production", "api.acme.com", ""); err != nil {
				t.Fatal(err)
			}
			return s
		},
		"another project": func(t *testing.T) *Service {
			s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "acme.com"}), seedProject("beta", kube.KusoProjectSpec{}))
			taker := site
			taker.Domains = []ServiceDomain{{Host: "api.acme.com"}}
			if _, err := s.AddService(ctx, "beta", taker); err != nil {
				t.Fatal(err)
			}
			return s
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := seed(t)
			if _, err := s.AddService(ctx, "alpha", web); err != nil {
				t.Fatal(err)
			}
			_, createErr := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "api", Runtime: "dockerfile", Port: 3000})
			if !errors.Is(createErr, ErrConflict) {
				t.Fatalf("a new service api: %v, want ErrConflict", createErr)
			}
			_, err := s.RenameService(ctx, "alpha", "web", "api")
			if !errors.Is(err, ErrConflict) || err.Error() != createErr.Error() {
				t.Errorf("rename web to api: %v, want what create says: %v", err, createErr)
			}
			requireOneEnvPerHost(t, s)
			if _, err := s.GetService(ctx, "alpha", "api"); !errors.Is(err, ErrNotFound) {
				t.Errorf("the refused rename left service api: %v", err)
			}
			if _, err := s.RenameService(ctx, "alpha", "web", "shop"); err != nil {
				t.Errorf("rename to a free name: %v", err)
			}
		})
	}
}

// A named environment's generated host follows the service's new name, as
// production's does, with its certificate host.
func TestRenameService_MovesNamedEnvHosts(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.test")
	ctx := t.Context()
	s := fakeServiceWithSecrets(t, nil, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "acme.com"}))
	add := func() {
		t.Helper()
		if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 3000}); err != nil {
			t.Fatal(err)
		}
		for _, env := range []CreateEnvRequest{{Name: "staging", Branch: "dev", ShareAddons: true}, {Name: "qa", Branch: "qa", ShareAddons: true, HostOverride: "qa.example.org"}} {
			if _, err := s.AddEnvironment(ctx, "alpha", "web", env); err != nil {
				t.Fatalf("add %s: %v", env.Name, err)
			}
		}
	}
	add()
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]string{
		"alpha-api-production": "api.acme.com",
		"alpha-api-staging":    "api-staging.acme.com",
		"alpha-api-qa":         "qa.example.org",
	} {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if err != nil {
			t.Fatal(err)
		}
		if e.Spec.Host != want || !slices.Equal(e.Spec.TLSHosts, []string{want}) {
			t.Errorf("%s: host %q, certificate for %v, want %q", env, e.Spec.Host, e.Spec.TLSHosts, want)
		}
	}
	// The old name and its staging host are free again; the chosen host is not.
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Port: 3000}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "dev", ShareAddons: true}); err != nil {
		t.Errorf("staging of a new web: %v", err)
	}
	requireOneEnvPerHost(t, s)
}

// A worker's domains are served by no environment, so another project can
// take one. Making a web service of the worker is then refused.
func TestPatchService_WorkerToWebChecksItsHosts(t *testing.T) {
	t.Setenv("KUSO_DOMAIN", "kuso.test")
	ctx := t.Context()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "acme.com"}), seedProject("beta", kube.KusoProjectSpec{}))
	worker := func(name string, domains ...ServiceDomain) {
		t.Helper()
		if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: name, Runtime: "worker",
			Image: &ServiceImageSpec{Repository: "ghcr.io/x/y", Tag: "1"}, Domains: domains}); err != nil {
			t.Fatal(err)
		}
	}
	worker("jobs", ServiceDomain{Host: "shop.example.com"})
	worker("mail")
	worker("free", ServiceDomain{Host: "free.example.com"})
	if _, err := s.AddService(ctx, "beta", CreateServiceRequest{Name: "site", Runtime: "dockerfile", Port: 3000,
		Domains: []ServiceDomain{{Host: "shop.example.com"}, {Host: "mail.acme.com"}}}); err != nil {
		t.Fatal(err)
	}
	runtime, port := "dockerfile", int32(3000)
	for _, name := range []string{"jobs", "mail"} {
		if _, err := s.PatchService(ctx, "alpha", name, PatchServiceRequest{Runtime: &runtime, Port: &port}); !errors.Is(err, ErrConflict) {
			t.Errorf("%s to a web service: %v, want ErrConflict", name, err)
		}
		if svc, err := s.GetService(ctx, "alpha", name); err != nil || svc.Spec.Runtime != "worker" {
			t.Errorf("%s after the refusal: %v, %v", name, svc, err)
		}
	}
	if _, err := s.PatchService(ctx, "alpha", "free", PatchServiceRequest{Runtime: &runtime, Port: &port}); err != nil {
		t.Fatalf("free to a web service: %v", err)
	}
	if got := envsByHost(t, s)["free.example.com"]; !slices.Equal(got, []string{"alpha-free-production"}) {
		t.Errorf("free.example.com is served by %v", got)
	}
	requireOneEnvPerHost(t, s)
}
