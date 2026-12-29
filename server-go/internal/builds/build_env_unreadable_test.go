package builds

import (
	"context"
	"fmt"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestCreate_RefusesWhenTheEnvsCannotBeRead(t *testing.T) {
	t.Parallel()
	const ref = "abcdef0123456789abcdef0123456789abcdef01"
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedServiceWithSecretEnv("alpha", "web", "alpha-db-conn", "url"),
		seedProductionEnv("alpha", "web"),
		seedStagingEnv("alpha", "web"),
	)
	mkSecret(t, s, "alpha-db-conn", "url", "postgres://PROD/db")
	mkSecret(t, s, "alpha-db-staging-conn", "url", "postgres://STAGING/db")
	fail := true
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("list", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		if fail {
			return true, nil, fmt.Errorf("etcdserver: request timed out")
		}
		return false, nil, nil
	})
	req := CreateBuildRequest{Branch: "develop", Ref: ref, TriggeredBy: "webhook"}
	if b, err := s.Create(context.Background(), "alpha", "web", req); err == nil {
		t.Fatalf("a staging build was made with DATABASE_URL=%s", b.Spec.BuildEnv["DATABASE_URL"])
	}
	fail = false
	b, err := s.Create(context.Background(), "alpha", "web", req)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := b.Spec.BuildEnv["DATABASE_URL"], BuildEnvSecretRef("alpha-db-staging-conn", "url"); got != want {
		t.Errorf("DATABASE_URL = %s, want %s", got, want)
	}
}
