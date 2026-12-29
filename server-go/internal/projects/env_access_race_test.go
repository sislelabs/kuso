package projects

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// A clear may only delete the Secret it read before it cleared the env.
func TestClearEnvPassword_DeletesOnlyWhatItRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, cs := accessFixture(t, kube.KusoEnvironmentSpec{})
	if _, err := s.SetEnvPassword(ctx, "alpha", "web", "staging", SetEnvPasswordRequest{Password: "correct horse"}); err != nil {
		t.Fatal(err)
	}
	sec := accessSecretIn(cs, accessSecret)
	sec.UID, sec.ResourceVersion = "uid-1", "41"
	if err := cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), sec, "kuso"); err != nil {
		t.Fatal(err)
	}
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	dyn.PrependReactor("update", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		moved := sec.DeepCopy()
		moved.ResourceVersion = "42"
		_ = cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("secrets"), moved, "kuso")
		return false, nil, nil
	})
	var got *string
	cs.PrependReactor("delete", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if p := a.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions; p != nil {
			got = p.ResourceVersion
		}
		return false, nil, nil
	})
	if err := s.ClearEnvPassword(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != "41" {
		t.Errorf("delete precondition = %v, want the version read before the env was cleared", got)
	}
}
