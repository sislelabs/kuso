package builds

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// C-3: one failed write to a fromService worker's env must keep the build
// retriable, not finish it with the worker on the old image.
func TestPoller_WorkerWriteFailureIsRetried(t *testing.T) {
	t.Parallel()
	build := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Ref: "def",
			Image: &kube.KusoImage{Repository: "registry/alpha/api", Tag: "def"}},
	}
	s := fakeService(t, seedBuild(build), seedService("alpha", "api"), seedProductionEnv("alpha", "api"),
		seedWorkerService("alpha", "worker", "api"), seedProductionEnv("alpha", "worker"))
	if _, err := s.Kube.Clientset.BatchV1().Jobs("kuso").Create(context.Background(), &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: "True"}}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var failed atomic.Bool
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		u, ok := a.(k8stesting.UpdateAction)
		if ok && u.GetObject().(metav1.Object).GetName() == "alpha-worker-production" && failed.CompareAndSwap(false, true) {
			return true, nil, errors.New("timeout")
		}
		return false, nil, nil
	})
	p := &Poller{Svc: s, Interval: time.Hour}
	for range 3 {
		if err := p.tick(context.Background()); err != nil {
			t.Fatalf("tick: %v", err)
		}
		drainPromotions(t, p)
	}
	if !failed.Load() {
		t.Fatal("the worker write was never attempted")
	}
	w, _ := s.Kube.GetKusoEnvironment(context.Background(), "kuso", "alpha-worker-production")
	if w.Spec.Image == nil || w.Spec.Image.Tag != "def" {
		t.Fatalf("worker image = %+v; the failed write was never retried", w.Spec.Image)
	}
}

// C-4: of two follows finishing out of order, the older must not take the
// worker back.
func TestFollowImage_OlderFollowLoses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	worker := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-jobs", Namespace: "kuso"},
		Spec:       kube.KusoServiceSpec{Project: "alpha", Runtime: "worker", FromService: "web"},
	}
	source := promoEnv("staging", "develop", "t2", "b2")
	kube.StampPromotedAt(source, time.Now())
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", worker),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", source),
		seedLabelledEnv("alpha", "jobs", "alpha-jobs-staging", "staging", "develop"))
	newer := *source.Spec.Image
	if err := s.FollowImage(ctx, source, newer, "b2"); err != nil {
		t.Fatal(err)
	}
	older := promoEnv("staging", "develop", "t1", "b1")
	if err := s.FollowImage(ctx, older, *older.Spec.Image, "b1"); err != nil {
		t.Fatal(err)
	}
	w, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-jobs-staging")
	if w.Spec.Image == nil || w.Spec.Image.Tag != "t2" {
		t.Fatalf("worker image = %+v, want t2", w.Spec.Image)
	}
	if w.Annotations[kube.AnnPromotedAt] != source.Annotations[kube.AnnPromotedAt] {
		t.Errorf("worker dated %q, want the source's deploy %q", w.Annotations[kube.AnnPromotedAt], source.Annotations[kube.AnnPromotedAt])
	}
}
