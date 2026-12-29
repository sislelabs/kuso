package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func TestHalfFailedDomainChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const host = "shop.example.com"
	add := func(s *Service) error {
		_, err := s.AddDomain(ctx, "p", "web", AddDomainRequest{Host: host})
		return err
	}
	remove := func(s *Service) error { _, err := s.RemoveDomain(ctx, "p", "web", host); return err }
	patch := func(s *Service) error {
		_, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Domains: &[]ServiceDomain{{Host: host}}})
		return err
	}
	for name, tc := range map[string]struct {
		had, wants bool
		do         func(*Service) error
	}{"add": {false, true, add}, "remove": {true, false, remove}, "patch": {false, true, patch}} {
		for _, finish := range []string{"retry", "leader"} {
			t.Run(name+"/"+finish, func(t *testing.T) {
				s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}),
					seedService("p", "web", kube.KusoServiceSpec{Project: "p"}),
					seedEnv("p", "web", "production", "main", "p-web-production"))
				if tc.had {
					if err := add(s); err != nil {
						t.Fatal(err)
					}
				}
				broken := true
				s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
					return broken, nil, apierrors.NewInternalError(errors.New("etcd"))
				})
				if err := tc.do(s); err == nil {
					t.Fatal("the first try should fail")
				}
				broken = false
				if finish == "retry" {
					if err := tc.do(s); err != nil {
						t.Fatalf("retry: %v", err)
					}
				} else {
					svcs, err := s.Kube.ListKusoServices(ctx, "")
					if err != nil {
						t.Fatal(err)
					}
					s.repairDomains(ctx, svcs)
				}
				env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "p-web-production")
				if err != nil || slices.Contains(env.Spec.AdditionalHosts, host) != tc.wants {
					t.Errorf("production serves %v (%v), want %s there: %v", env.Spec.AdditionalHosts, err, host, tc.wants)
				}
				if svc, _ := s.GetService(ctx, "p", "web"); len(owedDomains(svc)) != 0 {
					t.Errorf("still owed: %v", owedDomains(svc))
				}
			})
		}
	}
}

func TestAddDomain_OneHostTwoProjectsAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}), seedProject("q", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{Project: "p"}), seedEnv("p", "web", "production", "main", "p-web-production"),
		seedService("q", "web", kube.KusoServiceSpec{Project: "q"}), seedEnv("q", "web", "production", "main", "q-web-production"))
	s.Kube.Clientset = k8sfake.NewClientset()
	// Many rounds: one alone rarely gets both past the check.
	for i := range 12 {
		hosts := [2]string{fmt.Sprintf("a%d.example.com", i), fmt.Sprintf("a%d.example.com", i)}
		if i%2 == 1 {
			hosts = [2]string{fmt.Sprintf("*.w%d.example.com", i), fmt.Sprintf("b.w%d.example.com", i)}
		}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, project := range []string{"p", "q"} {
			wg.Go(func() {
				secret := ""
				if hosts[i][0] == '*' {
					secret = "wild-tls"
				}
				_, errs[i] = s.AddDomain(ctx, project, "web", AddDomainRequest{Host: hosts[i], TLSSecret: secret})
			})
		}
		wg.Wait()
		if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs...), ErrConflict) {
			t.Errorf("%v: got %v and %v, want one of them refused", hosts, errs[0], errs[1])
		}
	}
}

// The informer may not have what another replica wrote a moment ago.
func TestAddDomain_CacheLagsBehindTheLastChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}), seedProject("q", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{Project: "p"}), seedEnv("p", "web", "production", "main", "p-web-production"),
		seedService("q", "web", kube.KusoServiceSpec{Project: "q"}), seedEnv("q", "web", "production", "main", "q-web-production"))
	s.Kube.Clientset = k8sfake.NewClientset()
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	freeze := func() {
		old, err := dyn.Resource(kube.GVREnvironments).List(ctx, metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		dyn.PrependReactor("list", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, old.DeepCopy(), nil
		})
	}
	const host = "shop.example.com"
	freeze()
	if _, err := s.AddDomain(ctx, "p", "web", AddDomainRequest{Host: host}); err != nil {
		t.Fatal(err)
	}
	for _, h := range []AddDomainRequest{{Host: host}, {Host: "*.example.com", TLSSecret: "wild-tls"}} {
		if _, err := s.AddDomain(ctx, "q", "web", h); !errors.Is(err, ErrConflict) {
			t.Errorf("q added %s, which p has: %v", h.Host, err)
		}
	}
	dyn.ReactionChain = dyn.ReactionChain[1:]
	freeze()
	if _, err := s.RemoveDomain(ctx, "p", "web", host); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDomain(ctx, "q", "web", AddDomainRequest{Host: host}); err != nil {
		t.Errorf("p gave %s up: %v", host, err)
	}
}
