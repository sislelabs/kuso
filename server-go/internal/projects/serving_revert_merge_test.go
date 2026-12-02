package projects

import (
	"context"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// C-5: a revert takes back the keys it planned and no other. A key another
// request set while the revert wrote (its first write lost to that one) stays.
func TestServingRevert_KeepsAKeySetMeanwhile(t *testing.T) {
	t.Parallel()
	s, op := servingFixture(t, kube.KusoServiceSpec{Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}, Port: 80},
		managedSecret("alpha", "web", map[string]string{"TOKEN": "one"}))
	ctx := context.Background()
	op.roll("alpha-web-production", 1)
	if _, err := s.SetEnvValue(ctx, "alpha", "web", "TOKEN", "two"); err != nil {
		t.Fatal(err)
	}
	op.roll("alpha-web-production", 0)

	cs := s.Kube.Clientset.(*kubefake.Clientset)
	name := kube.ServiceSecretName("alpha", "web")
	var raced atomic.Bool
	cs.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		u := a.(k8stesting.UpdateAction)
		if u.GetObject().(*corev1.Secret).Name != name || !raced.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		obj, err := cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("secrets"), "kuso", name)
		if err != nil {
			return true, nil, err
		}
		sec := obj.(*corev1.Secret).DeepCopy()
		sec.Data["STRIPE_KEY"] = []byte("sk")
		if err := cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), sec, "kuso"); err != nil {
			return true, nil, err
		}
		return true, nil, apierrors.NewConflict(corev1.Resource("secrets"), name, nil)
	})
	revertServing(t, s)
	if !raced.Load() {
		t.Fatal("the revert wrote no secret")
	}
	got := s.readSecretData(ctx, "kuso", "alpha", name)
	if got["TOKEN"] != "one" {
		t.Errorf("TOKEN = %q, want it reverted to one", got["TOKEN"])
	}
	if got["STRIPE_KEY"] != "sk" {
		t.Errorf("STRIPE_KEY = %q: the revert removed a key it never planned to touch", got["STRIPE_KEY"])
	}
}
