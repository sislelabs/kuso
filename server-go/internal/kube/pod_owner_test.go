package kube

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

// A pod whose labels are pinned belongs to the service its env names; every
// other pod is returned as it is.
func TestPinnedPodBelongsToItsEnvsService(t *testing.T) {
	pod := func(name, inst, svc string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: name, Labels: map[string]string{
			"app.kubernetes.io/name": envChartName, instanceLabel: inst, LabelService: svc, LabelEnv: "staging",
		}}}
	}
	cs := kubefake.NewSimpleClientset(
		pod("moved", "p-web-staging-production", "p-web-staging"),
		pod("plain", "p-web-qa", "p-web"),
	)
	pinned := crd(GVREnvironments, "KusoEnvironment", "kuso", "p-web-staging-production", map[string]any{
		"project": "p", "service": "p-web", "kind": "custom",
		"workloadLabels": map[string]any{"service": "p-web-staging", "kind": "production"},
	})
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		GVRKuso: "KusoList", GVRProjects: "KusoProjectList", GVRServices: "KusoServiceList", GVREnvironments: "KusoEnvironmentList",
		GVRAddons: "KusoAddonList", GVRBuilds: "KusoBuildList", GVRCrons: "KusoCronList", GVRRuns: "KusoRunList",
	}, pinned, crd(GVREnvironments, "KusoEnvironment", "kuso", "p-web-qa", map[string]any{"project": "p", "service": "p-web"}))
	c := &Client{Clientset: cs, Dynamic: dyn}
	c.Cache = NewCache(c)
	c.Cache.Start()
	t.Cleanup(c.Cache.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.Cache.WaitForSync(ctx) {
		t.Fatal("sync timed out")
	}
	for name, want := range map[string]string{"p-web-staging-production": "p-web", "p-web-qa": "p-web"} {
		pods, ok := c.Cache.ListPodsByInstance("kuso", name)
		if !ok || len(pods) != 1 || pods[0].Labels[LabelService] != want {
			t.Fatalf("%s: %v %+v, want service %s", name, ok, pods, want)
		}
	}
	live, _ := cs.CoreV1().Pods("kuso").Get(ctx, "moved", metav1.GetOptions{})
	if live.Labels[LabelService] != "p-web-staging" {
		t.Error("the shared pod object was changed")
	}
}
