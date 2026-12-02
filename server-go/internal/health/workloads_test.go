package health

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func workloadPod(name, instance string, created time.Time, waiting string, ready bool) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.NewTime(created),
		Labels: map[string]string{"kuso.sislelabs.com/project": "shop", "kuso.sislelabs.com/service": "shop-web", "app.kubernetes.io/instance": instance}}}
	cs := corev1.ContainerStatus{Name: "app", Ready: ready}
	if waiting != "" {
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting}
		cs.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137}
	}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{cs}
	if ready {
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	}
	return p
}

func TestBadWorkloads_GroupsByEnvAndSeesTheServingPod(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	job := workloadPod("migrate", "shop-web-production", t0, "CrashLoopBackOff", false)
	job.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "migrate"}}
	got := BadWorkloads([]*corev1.Pod{
		workloadPod("web-new-2", "shop-web-production", t0.Add(time.Minute), "CrashLoopBackOff", false),
		workloadPod("web-new-1", "shop-web-production", t0, "CrashLoopBackOff", false),
		workloadPod("web-old", "shop-web-production", t0.Add(-time.Hour), "", true),
		workloadPod("web-staging", "shop-web-staging", t0, "ImagePullBackOff", false),
		job,
	})
	if len(got) != 2 {
		t.Fatalf("workloads = %+v", got)
	}
	prod, stg := got[0], got[1]
	if prod.EnvCR != "shop-web-production" || prod.Service != "web" || !prod.Serving || !prod.OOM || !prod.Since.Equal(t0) {
		t.Fatalf("production = %+v", prod)
	}
	if stg.Serving || stg.Reason != "ImagePullBackOff" {
		t.Fatalf("staging = %+v", stg)
	}
}
