package handlers

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A node can refuse pods for memory while little of it is in use: what
// counts is what its pods ask for (U-3).
func TestNodeMemoryReserved_CountsRequestsNotUse(t *testing.T) {
	t.Parallel()
	pod := func(name, phase, mem string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
			Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "app",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(mem)}}}}},
			Status: corev1.PodStatus{Phase: corev1.PodPhase(phase)}}
	}
	cs := kubefake.NewSimpleClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"},
			Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")}}},
		pod("pg", "Running", "3Gi"),
		pod("web", "Pending", "768Mi"),
		pod("job", "Succeeded", "4Gi"),
	)
	listKinds := map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList",
		kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	}
	c := &kube.Client{Clientset: cs, Dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)}
	c.Cache = kube.NewCache(c)
	c.Cache.Start()
	t.Cleanup(c.Cache.Stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !c.Cache.WaitForSync(ctx) {
		t.Fatal("cache never synced")
	}
	got := (&ProjectsHandler{Kube: c}).nodeMemoryReserved()
	if got["n1"] != 93 {
		t.Fatalf("reserved = %v, want n1: 93 (3.75Gi of 4Gi; the finished job doesn't count)", got)
	}
}
