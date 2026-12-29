package imagerelease

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

// fakeKube builds a *kube.Client backed by dynamic/fake, mirroring
// projects_test.go's fakeService helper.
func fakeKube(t *testing.T, seeds ...seed) *kube.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	listKinds := map[schema.GroupVersionResource]string{
		kube.GVRKuso:         "KusoList",
		kube.GVRProjects:     "KusoProjectList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRBuilds:       "KusoBuildList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, listKinds)
	for _, s := range seeds {
		if err := dyn.Tracker().Create(s.gvr, s.obj, s.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s: %v", s.obj.GetName(), err)
		}
	}
	return &kube.Client{Dynamic: dyn}
}

type seed struct {
	gvr schema.GroupVersionResource
	obj *unstructured.Unstructured
}

func seedEnv(name string, spec kube.KusoEnvironmentSpec) seed {
	obj := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels: map[string]string{
				kube.LabelProject: spec.Project,
				kube.LabelService: spec.Service,
				kube.LabelEnv:     spec.Kind,
			},
		},
		Spec: spec,
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		panic(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   kube.GVREnvironments.Group,
		Version: kube.GVREnvironments.Version,
		Kind:    "KusoEnvironment",
	})
	return seed{gvr: kube.GVREnvironments, obj: u}
}

// A fixed 30 minutes ended the watch while a longer hook still ran.
func TestReleaseTimeoutOutlastsTheHook(t *testing.T) {
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Release: &kube.KusoReleaseSpec{TimeoutSeconds: 3600}}}
	if got := releaseTimeout(e); got <= time.Hour {
		t.Errorf("watch ends after %s, the hook may run an hour", got)
	}
}
