package builds

import (
	"context"
	"errors"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func failSecretReads(s *Service, on *bool) {
	s.Kube.Clientset.(*kubefake.Clientset).PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return *on, nil, errors.New("etcdserver: request timed out")
	})
}

func TestCreate_FailsWhenABuildSecretCannotBeRead(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedServiceWithSecretEnv("alpha", "web", "alpha-db-conn", "url"),
		seedProductionEnv("alpha", "web"),
	)
	mkSecret(t, s, "alpha-db-conn", "url", "postgres://PROD/db")
	down := true
	failSecretReads(s, &down)
	req := CreateBuildRequest{Branch: "main", Ref: strings.Repeat("a", 40), TriggeredBy: "webhook"}
	if b, err := s.Create(context.Background(), "alpha", "web", req); err == nil {
		t.Fatalf("created with buildEnv %v, want an error", b.Spec.BuildEnv)
	} else if errors.Is(err, ErrInvalid) {
		t.Errorf("%v reads as final, want it retried", err)
	}
	down = false
	b, err := s.Create(context.Background(), "alpha", "web", req)
	if err != nil {
		t.Fatal(err)
	}
	if b.Spec.BuildEnv["DATABASE_URL"] == "" {
		t.Errorf("buildEnv after the retry: %v", b.Spec.BuildEnv)
	}
}

func TestBuildLogRedactor_WithholdsWhenASecretCannotBeRead(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedBuild(&kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Ref: "def"},
	}))
	mkSecret(t, s, kube.ServiceSecretName("alpha", "api"), "STRIPE_KEY", "sk_live_51abcdef")
	down := true
	failSecretReads(s, &down)
	if got := s.BuildLogRedactor(context.Background(), "kuso", "alpha-api-def")("RUN echo sk_live_51abcdef"); strings.Contains(got, "sk_live") {
		t.Errorf("streamed %q", got)
	}
	down = false
	if got := s.BuildLogRedactor(context.Background(), "kuso", "alpha-api-def")("RUN echo sk_live_51abcdef"); got != "RUN echo [redacted]" {
		t.Errorf("streamed %q", got)
	}
}
