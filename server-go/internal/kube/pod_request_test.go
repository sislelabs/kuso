package kube

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestRequestsOf_CountsLikeTheScheduler(t *testing.T) {
	req := func(cpu, mem string) corev1.ResourceRequirements {
		return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu), corev1.ResourceMemory: resource.MustParse(mem)}}
	}
	p := &corev1.Pod{Spec: corev1.PodSpec{
		Containers:     []corev1.Container{{Resources: req("250m", "256Mi")}, {Resources: req("250m", "256Mi")}},
		InitContainers: []corev1.Container{{Resources: req("100m", "1Gi")}},
		Overhead:       corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
	}}
	if got, want := RequestsOf(p), (PodRequests{CPUMilli: 500, MemBytes: 1088 << 20}); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
