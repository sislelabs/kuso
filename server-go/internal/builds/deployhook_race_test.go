package builds

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

// Two people enabling the hook at once must get the same, working URL.
func TestDeployHook_ConcurrentEnableAgrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("shop", "main", "https://github.com/acme/api", 0), seedService("shop", "api"))
	cs := s.Kube.Clientset.(*kubefake.Clientset)
	other := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: DeployHookSecretName("shop", "api"), Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/project": "shop", "kuso.sislelabs.com/service": "api"}},
		Data: map[string][]byte{deployHookTokenKey: []byte("theirs")},
	}
	cs.PrependReactor("create", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		_ = cs.Tracker().Add(other)
		return false, nil, nil
	})
	tok, err := s.EnsureDeployHook(ctx, "shop", "api", false)
	if err != nil || tok != "theirs" {
		t.Fatalf("token %q err %v, want the winner's", tok, err)
	}
	if !s.VerifyDeployHook(ctx, "shop", "api", "theirs") {
		t.Error("the first caller's URL is dead")
	}
}
