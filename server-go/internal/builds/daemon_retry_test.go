package builds

import (
	"context"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
)

// A build whose daemon went away runs again under its own id, once; a
// cancelled one and any other failure don't.
func TestRetryLostDaemon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	lost := failures.Classify([]string{"ERROR: failed to receive status: rpc error: code = Unavailable desc = error reading from server: EOF"}, failures.Signal{})
	if lost.Kind != failures.KindBuildDaemonLost {
		t.Fatalf("kind = %s", lost.Kind)
	}
	b := &kube.KusoBuild{ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso", Annotations: map[string]string{annPhase: "running"}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web"}}
	done := &kube.KusoBuild{ObjectMeta: metav1.ObjectMeta{Name: "b2", Namespace: "kuso"}, Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Done: true}}
	s := fakeService(t, seedBuild(b), seedBuild(done))
	cs := kubefake.NewSimpleClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso"}})
	s.Kube.Clientset = cs
	p := &Poller{Svc: s}
	if p.retryLostDaemon(ctx, "kuso", b, failures.Classification{Kind: failures.KindBuildOOM}) {
		t.Error("retried a build that ran out of memory")
	}
	if p.retryLostDaemon(ctx, "kuso", done, lost) {
		t.Error("retried a finished build")
	}
	if !p.retryLostDaemon(ctx, "kuso", b, lost) {
		t.Fatal("not retried")
	}
	got, _ := s.Kube.GetKusoBuild(ctx, "kuso", "b1")
	if got.Annotations[annPhase] != "pending" || got.Annotations[AnnDaemonRetry] == "" {
		t.Errorf("build = %+v", got.Annotations)
	}
	if jobs, _ := cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{}); len(jobs.Items) != 0 {
		t.Error("the failed job still holds the name")
	}
	if p.retryLostDaemon(ctx, "kuso", b, lost) {
		t.Error("retried twice")
	}
}

// A retried build that then succeeds doesn't keep "building again" as its
// reason in build list.
func TestDaemonRetryMessageClearedOnSuccess(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web"},
			Annotations: map[string]string{AnnDaemonRetry: "2026-12-05T00:00:00Z", annMessage: "the build daemon went away; building again"}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Branch: "main", Ref: "main-x",
			Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "t1"}},
	}
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"), seedBuild(b),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", promoEnv("production", "main", "t0", "b0")))
	if err := (&Poller{Svc: s}).markSucceeded(ctx, "kuso", b); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Kube.GetKusoBuild(ctx, "kuso", "b1")
	if m := got.Annotations[annMessage]; m != "" {
		t.Errorf("message = %q", m)
	}
}
