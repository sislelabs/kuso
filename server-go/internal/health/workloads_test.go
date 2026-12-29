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
	t.Parallel()
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	job := workloadPod("migrate", "shop-web-production", t0, "CrashLoopBackOff", false)
	job.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "migrate"}}
	got := BadWorkloads([]*corev1.Pod{
		workloadPod("web-new-2", "shop-web-production", t0.Add(time.Minute), "CrashLoopBackOff", false),
		workloadPod("web-new-1", "shop-web-production", t0, "CrashLoopBackOff", false),
		workloadPod("web-old", "shop-web-production", t0.Add(-time.Hour), "", true),
		workloadPod("web-staging", "shop-web-staging", t0, "ImagePullBackOff", false),
		job,
	}, t0.Add(time.Hour))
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

func pendingPod(name, instance string, since time.Time, msg string) *corev1.Pod {
	p := workloadPod(name, instance, since, "", false)
	p.Status.ContainerStatuses = nil
	p.Status.Phase = corev1.PodPending
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable, Message: msg, LastTransitionTime: metav1.NewTime(since)}}
	return p
}

func TestBadWorkloads_PodNoNodeHasRoomFor(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	const msg = "0/3 nodes are available: 3 Insufficient memory. preemption: 0/3 nodes are available: 3 No preemption victims found for incoming pod."
	pg := pendingPod("pg-0", "shop-pg", now.Add(-15*time.Minute), msg)
	pg.Labels["kuso.sislelabs.com/addon"] = "shop-pg"
	got := BadWorkloads([]*corev1.Pod{
		pendingPod("web-new", "shop-web-production", now.Add(-15*time.Minute), msg),
		workloadPod("web-old", "shop-web-production", now.Add(-time.Hour), "", true),
		pendingPod("web-stg", "shop-web-staging", now.Add(-30*time.Second), msg),
		pg,
	}, now)
	if len(got) != 2 {
		t.Fatalf("a pod waiting 30s is not stuck yet; workloads = %+v", got)
	}
	addon, prod := got[0], got[1]
	if addon.Addon != "shop-pg" || addon.Reason != corev1.PodReasonUnschedulable || addon.SchedulerMessage != msg {
		t.Fatalf("addon = %+v", addon)
	}
	if prod.EnvCR != "shop-web-production" || prod.Reason != corev1.PodReasonUnschedulable || !prod.Serving {
		t.Fatalf("production = %+v", prod)
	}
}
