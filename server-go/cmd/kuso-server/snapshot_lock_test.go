package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

func snapshotLab(t *testing.T) (*snapshotAdapter, *kubefake.Clientset) {
	t.Helper()
	oldEvery, oldWait := snapshotPollInterval, snapshotPollTimeout
	snapshotPollInterval, snapshotPollTimeout = 10*time.Millisecond, 2*time.Second
	t.Cleanup(func() { snapshotPollInterval, snapshotPollTimeout = oldEvery, oldWait })
	cs := kubefake.NewClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: snapshotBackupSecretName, Namespace: "kuso"}})
	kubetest.Strict(cs)
	// Jobs finish as soon as they are made.
	cs.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
		a.(k8stesting.CreateAction).GetObject().(*batchv1.Job).Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
		return false, nil, nil
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList",
	})
	return newSnapshotAdapter(&kube.Client{Clientset: cs, Dynamic: dyn}, "kuso"), cs
}

// Two services of one repo are promoted in the same second.
func TestCreateSnapshotJob_SameSecondTwice(t *testing.T) {
	a, _ := snapshotLab(t)
	keys := make([]string, 4)
	errs := make([]error, len(keys))
	var wg sync.WaitGroup
	for i := range keys {
		wg.Go(func() { keys[i], errs[i] = a.CreateSnapshotJob(context.Background(), "shop", "db", "pre-deploy", "b") })
	}
	wg.Wait()
	seen := map[string]bool{}
	for i, k := range keys {
		if errs[i] != nil {
			t.Errorf("snapshot %d: %v", i, errs[i])
		}
		if seen[k] {
			t.Errorf("key %s used twice", k)
		}
		seen[k] = true
	}
}

// A deploy that meets a restore waits for it, and gives up saying why.
func TestCreateSnapshotJob_WaitsForARestore(t *testing.T) {
	a, cs := snapshotLab(t)
	ctx := context.Background()
	if err := cs.Tracker().Create(batchv1.SchemeGroupVersion.WithResource("jobs"), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "kuso",
		Labels: map[string]string{"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": "shop-db"}}}, "kuso"); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = cs.BatchV1().Jobs("kuso").Delete(ctx, "r", metav1.DeleteOptions{})
	}()
	if _, err := a.CreateSnapshotJob(ctx, "shop", "db", "pre-deploy", "b"); err != nil {
		t.Fatal(err)
	}
	if _, err := addonop.For(a.kc).Lock(ctx, "kuso", "shop-db", addonop.Image, time.Minute); err != nil {
		t.Fatalf("the snapshot kept the lock: %v", err)
	}
	snapshotPollTimeout = 50 * time.Millisecond
	if _, err := a.CreateSnapshotJob(ctx, "shop", "db", "pre-deploy", "b"); !errors.Is(err, addonop.ErrBusy) {
		t.Errorf("err = %v, want busy", err)
	}
}
