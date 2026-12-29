package volbackup

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
)

// CON-2: no env write, and no wake, starts a held env before its volume Job
// is done with the files.
func TestHold_NothingStartsAHeldEnv(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)},
		&kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}, boundPVC(), deployment(), restoreJob(start))
	r.tick(ctx, false)
	for name, update := range map[string]func(context.Context, string, string, func(*kube.KusoEnvironment) error) (*kube.KusoEnvironment, error){
		"update": r.Kube.UpdateKusoEnvironmentWithRetry, "bookkeeping": r.Kube.UpdateKusoEnvironmentBookkeeping,
	} {
		got, err := update(ctx, "kuso", testEnv, func(e *kube.KusoEnvironment) error { e.Spec.Stopped = false; return nil })
		if err != nil || !got.Spec.Stopped || !getEnv(t, r).Spec.Stopped {
			t.Errorf("%s started a held env: %v", name, err)
		}
	}
	if err := scaledown.Wake(ctx, r.Kube, nil, "kuso", testEnv, start); !errors.Is(err, scaledown.ErrStopped) {
		t.Errorf("wake of a held env: %v", err)
	}
	if d, _ := cs.AppsV1().Deployments("kuso").Get(ctx, testEnv, metav1.GetOptions{}); *d.Spec.Replicas != 0 {
		t.Errorf("replicas = %d", *d.Spec.Replicas)
	}
}

// A start that went past the API costs the Job another settle: the operator
// may still be scaling the pods up, with none listed yet.
func TestHold_RestoppedEnvSettlesAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	job := restoreJob(start)
	r, cs, now := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)},
		&kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}, boundPVC(), deployment(), job)
	suspended := func() bool {
		j, err := cs.BatchV1().Jobs("kuso").Get(ctx, job.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return j.Spec.Suspend != nil && *j.Spec.Suspend
	}
	r.tick(ctx, false)
	*now = now.Add(time.Minute)
	raw, err := r.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, testEnv, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	_ = unstructured.SetNestedField(raw.Object, false, "spec", "stopped")
	if _, err := r.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Update(ctx, raw, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	r.tick(ctx, false)
	if !getEnv(t, r).Spec.Stopped || !suspended() {
		t.Fatalf("stopped=%v suspended=%v right after a start", getEnv(t, r).Spec.Stopped, suspended())
	}
	*now = now.Add(settle)
	r.tick(ctx, false)
	if suspended() {
		t.Error("the Job never ran")
	}
}

// A stop saved between release's read of the service and its env write finds
// the env already stopped and so leaves no trace on it.
func TestHold_StopSavedDuringRelease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}
	job := restoreJob(time.Now())
	r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)}, svc, boundPVC(), deployment(), job)
	r.tick(ctx, false)
	_ = cs.BatchV1().Jobs("kuso").Delete(ctx, job.Name, metav1.DeleteOptions{})
	dyn := r.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	dyn.PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		o, err := dyn.Tracker().Get(kube.GVRServices, "kuso", "alpha-web")
		if err != nil {
			t.Error(err)
			return false, nil, nil
		}
		u := o.(*unstructured.Unstructured).DeepCopy()
		_ = unstructured.SetNestedField(u.Object, true, "spec", "stopped")
		if err := dyn.Tracker().Update(kube.GVRServices, u, "kuso"); err != nil {
			t.Error(err)
		}
		return false, nil, nil
	})
	r.tick(ctx, false)
	if e := getEnv(t, r); !e.Spec.Stopped || e.Annotations[kube.AnnVolumeHold] != "" {
		t.Errorf("stopped=%v hold=%q", e.Spec.Stopped, e.Annotations[kube.AnnVolumeHold])
	}
}
