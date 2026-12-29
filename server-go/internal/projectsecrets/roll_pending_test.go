package projectsecrets

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// C-7: an env the new value did not restart is the caller's to know about.
func TestSetKey_FailedRollIsReported(t *testing.T) {
	t.Parallel()
	const ns, project = "kuso", "alpha"
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			kube.GVREnvironments: "KusoEnvironmentList",
			kube.GVRServices:     "KusoServiceList",
		})
	seedUnstructured(t, dyn, kube.GVRServices, "KusoService", svcWithKeys("web", nil))
	seedUnstructured(t, dyn, kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: ns, Labels: map[string]string{kube.LabelProject: project}},
		Spec:       kube.KusoEnvironmentSpec{EnvFromSecrets: []string{SecretName(project)}},
	})
	dyn.PrependReactor("patch", "kusoenvironments", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("timeout")
	})
	s := New(&kube.Client{Clientset: kubefake.NewSimpleClientset(), Dynamic: dyn}, ns)
	if _, err := s.SetKey(context.Background(), project, "TOKEN", "v", SetOptions{}); !errors.Is(err, ErrRollPending) {
		t.Fatalf("SetKey: err = %v, want ErrRollPending", err)
	}
}
