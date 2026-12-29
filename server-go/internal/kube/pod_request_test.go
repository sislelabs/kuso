package kube

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func memReq(q string) corev1.ResourceRequirements {
	return corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(q)}}
}

func TestPodMemoryRequest_CountsLikeTheScheduler(t *testing.T) {
	t.Parallel()
	p := &corev1.Pod{Spec: corev1.PodSpec{
		Containers:     []corev1.Container{{Resources: memReq("256Mi")}, {Resources: memReq("256Mi")}},
		InitContainers: []corev1.Container{{Resources: memReq("1Gi")}},
		Overhead:       corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")},
	}}
	if got, want := PodMemoryRequest(p), int64(1088<<20); got != want {
		t.Fatalf("init container larger than the sum: got %d, want %d", got, want)
	}
	p.Spec.InitContainers = nil
	if got, want := PodMemoryRequest(p), int64(576<<20); got != want {
		t.Fatalf("containers summed: got %d, want %d", got, want)
	}
}
