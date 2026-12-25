package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// No operator runs in these tests.
func init() { addonInstallWait = 0 }

// TestEnvGroupRollbackWaitsForTheOperator: the operator is still installing
// the copied addon when its create is undone, and makes its disk meanwhile.
func TestEnvGroupRollbackWaitsForTheOperator(t *testing.T) {
	ctx := context.Background()
	addon := seedAddon("p", "db-qa", "postgres")
	addon.obj.SetLabels(map[string]string{labelProject: "p", labelEnv: "qa"})
	addon.obj.SetAnnotations(map[string]string{annEnvGroupOp: "op1"})
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}), addon)
	cs := k8sfake.NewSimpleClientset()
	s.Kube.Clientset = cs
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	installed := make(chan error, 1)
	addonInstallWait = 10 * time.Second
	defer func() { addonInstallWait = 0 }()
	go func() {
		time.Sleep(200 * time.Millisecond)
		_, _ = s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Patch(ctx, "p-db-qa", types.MergePatchType,
			[]byte(`{"metadata":{"finalizers":["helm.sdk.operatorframework.io/uninstall-release"]}}`), metav1.PatchOptions{})
	}()
	dyn.PrependReactor("delete", "kusoaddons", func(k8stesting.Action) (bool, runtime.Object, error) {
		o, err := dyn.Tracker().Get(kube.GVRAddons, "kuso", "p-db-qa")
		if err != nil || len(o.(*unstructured.Unstructured).GetFinalizers()) == 0 {
			t.Errorf("deleted before the operator had installed it (%v)", err)
		}
		go func() {
			time.Sleep(200 * time.Millisecond)
			_, err := cs.CoreV1().PersistentVolumeClaims("kuso").Create(ctx, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
				Name: "data-p-db-qa-0", Labels: map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "p-db-qa"}}}, metav1.CreateOptions{})
			installed <- errors.Join(err, dyn.Tracker().Delete(kube.GVRAddons, "kuso", "p-db-qa"))
		}()
		return true, nil, nil
	})
	if err := s.rollbackEnvGroup(ctx, "kuso", "p", "qa", "op1"); err != nil {
		t.Fatal(err)
	}
	if err := <-installed; err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	if left, err := s.retainedAddonPVCs(ctx, "kuso", "p-db-qa"); err != nil || len(left) != 0 {
		t.Errorf("disks left behind: %v (%v); the next group of that name is refused", left, err)
	}
}
