package projects

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func failReads(s *Service, verb, resource string, when func() bool) {
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		if when() {
			return true, nil, fmt.Errorf("etcdserver: request timed out")
		}
		return false, nil, nil
	})
}

func TestLeavingWorkerWithoutTheProjectSavesNoWrongHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "shop.example.com"}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "worker", Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	svc.Spec.Runtime = "dockerfile"
	fail := true
	failReads(s, "get", "kusoprojects", func() bool { return fail })
	err = s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, changedFields{Runtime: true})
	fail = false
	if host := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Host; err == nil || host != "" {
		t.Errorf("err = %v, host = %q; want an error and no host", err, host)
	}
}

func TestDefaultBranchChangeStopsWhenServicesCantBeListed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "https://github.com/e/a", DefaultBranch: "main"}}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Repo: &kube.KusoRepoRef{URL: "https://github.com/e/a", DefaultBranch: "main"}}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	fail := true
	failReads(s, "list", "kusoservices", func() bool { return fail })
	if err := s.propagateDefaultBranch(ctx, "alpha", "main", "develop"); err == nil {
		t.Error("restamping went ahead without knowing which services are pinned")
	}
	if _, err := s.Update(ctx, "alpha", UpdateProjectRequest{DefaultRepo: &CreateProjectRepoSpec{DefaultBranch: "develop"}}); err == nil {
		t.Error("the update reported success")
	}
	fail = false
	if b := envByName(t, s, "alpha", "web")["alpha-web-production"].Spec.Branch; b != "main" {
		t.Errorf("a service pinned to main now deploys %q", b)
	}
	if p, err := s.Get(ctx, "alpha"); err != nil || p.Spec.DefaultRepo.DefaultBranch != "main" {
		t.Errorf("the project was changed anyway: %+v, %v", p.Spec.DefaultRepo, err)
	}
}

func TestNamedEnvKeepsItsVariablesWhenItsSiblingsCantBeListed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const staging = "http://alpha-api-staging-production.kuso.svc.cluster.local"
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedMigratedEnv("alpha", "api", "staging", nil),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Port: 8080, EnvVars: []kube.KusoEnvVar{{Name: "API_URL", Value: "http://alpha-api-production.kuso.svc.cluster.local"}}}),
		seedEnv("alpha", "web", "staging", "stage", "alpha-web-staging"),
	)
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	propagate := func() error {
		return s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, changedFields{EnvVars: true})
	}
	if err := propagate(); err != nil {
		t.Fatal(err)
	}
	fail := true
	lists := 0
	failReads(s, "list", "kusoenvironments", func() bool {
		lists++
		return fail && lists == 2 // the first finds web's own envs
	})
	err = propagate()
	fail = false
	if got := renameVars(t, envByName(t, s, "alpha", "web")["alpha-web-staging"].Spec.EnvVars)["API_URL"]; err == nil || got != staging {
		t.Errorf("err = %v, API_URL = %q; want an error and %q kept", err, got, staging)
	}
}
