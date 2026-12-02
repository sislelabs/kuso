package projects

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

// C-6: a base-domain change one env missed is reported and owed, and the
// repair loop (or saving the same value again) brings that env over.
func TestUpdate_BaseDomainMissIsOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x", DefaultBranch: "main"}, BaseDomain: "a.example.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedService("alpha", "api", kube.KusoServiceSpec{Project: "alpha", Port: 3000}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "api", "production", "main", "alpha-api-production"),
	)
	for _, svc := range []string{"web", "api"} {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-"+svc+"-production")
		if err != nil {
			t.Fatal(err)
		}
		e.Spec.Host = svc + ".a.example.com"
		if _, err := putEnvFixture(ctx, s.Kube, "kuso", e); err != nil {
			t.Fatal(err)
		}
	}
	var failOnce atomic.Bool
	failOnce.Store(true)
	s.Kube.Dynamic = kubetest.Hook(s.Kube.Dynamic, func(verb, resource, name string) error {
		if verb == "update" && name == "alpha-api-production" && failOnce.CompareAndSwap(true, false) {
			return errors.New("timeout")
		}
		return nil
	})
	newBase := "b.example.com"
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{BaseDomain: &newBase}); !errors.Is(err, ErrPropagationPending) {
		t.Fatalf("Update: err = %v, want ErrPropagationPending", err)
	}
	host := func(svc string) string {
		e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-"+svc+"-production")
		return e.Spec.Host
	}
	if host("api") != "api.a.example.com" || host("web") != "web.b.example.com" {
		t.Fatalf("setup: api %s web %s", host("api"), host("web"))
	}
	s.repairPropagation(ctx, time.Now())
	if host("api") != "api.b.example.com" {
		t.Errorf("after the repair api is on %s", host("api"))
	}
	p, _ := s.Kube.GetKusoProject(ctx, "kuso", "alpha")
	if len(owedBaseDomains(p)) != 0 {
		t.Errorf("still owed: %v", owedBaseDomains(p))
	}
}
