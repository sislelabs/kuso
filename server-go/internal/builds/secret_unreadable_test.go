package builds

import (
	"context"
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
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

type storedLogs struct{ logs []string }

func (l *storedLogs) SaveBuildRecord(context.Context, BuildArchiveRecord) error { return nil }

func (l *storedLogs) SaveBuildLog(_ context.Context, _, _, _, _, logs string) error {
	l.logs = append(l.logs, logs)
	return nil
}

// A log archived while a secret could not be read kept it unmasked for good.
func TestArchiveLogs_WithholdsWhenASecretCannotBeRead(t *testing.T) {
	old := secretReadRetry
	secretReadRetry = 0
	t.Cleanup(func() { secretReadRetry = old })
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Ref: "def"},
	}
	s := fakeService(t, seedBuild(b))
	// The fake clientset answers every log request with "fake logs".
	mkSecret(t, s, kube.ServiceSecretName("alpha", "api"), "STRIPE_KEY", "fake logs")
	if _, err := s.Kube.Clientset.CoreV1().Pods("kuso").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": b.Name}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "build"}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	down := true
	failSecretReads(s, &down)
	got := &storedLogs{}
	p := &Poller{Svc: s, LogArchive: got}
	p.archiveLogs(context.Background(), "kuso", b, "succeeded")
	down = false
	p.archiveLogs(context.Background(), "kuso", b, "succeeded")
	if len(got.logs) != 2 || got.logs[0] != logWithheldNote || !strings.Contains(got.logs[1], redactedMarker) {
		t.Errorf("stored %q", got.logs)
	}
}
