package reconcilehealth

import (
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestOperatorMemoryWarnsBeforeOOM(t *testing.T) {
	t.Parallel()
	pod := corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "op-1"}}
	pod.Spec.Containers = []corev1.Container{{Name: "manager", Resources: corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}}}
	metrics := func(mem string) []byte {
		return []byte(`{"items":[{"metadata":{"name":"op-1"},"containers":[{"name":"manager","usage":{"cpu":"1","memory":"` + mem + `"}}]}]}`)
	}
	if iss, ok := classifyOperatorMemory([]corev1.Pod{pod}, metrics("600Mi")); ok {
		t.Fatalf("600Mi of 1Gi flagged: %+v", iss)
	}
	iss, ok := classifyOperatorMemory([]corev1.Pod{pod}, metrics("950Mi"))
	if !ok || iss.Kind != KindOperatorMemory || !strings.Contains(iss.RunbookCmd, "memory=2048Mi") || !strings.Contains(iss.RunbookCmd, "GOMEMLIMIT=1638MiB") {
		t.Fatalf("950Mi of 1Gi: %v %+v", ok, iss)
	}
	pod.Spec.Containers[0].Resources.Limits = nil
	if _, ok := classifyOperatorMemory([]corev1.Pod{pod}, metrics("950Mi")); ok {
		t.Fatal("a container without a limit can't be near it")
	}
}

// SC-2: blocked operator workers leave new CRs with no status and log
// nothing, so the age of an untouched CR is the only sign.
func TestOperatorStalledNamesUntouchedCRs(t *testing.T) {
	t.Parallel()
	now := time.Now()
	old := metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-16 * time.Minute))}
	young := metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-time.Minute))}
	deleting := old
	deleting.DeletionTimestamp = &metav1.Time{Time: now}
	seen := map[string]any{"conditions": []any{map[string]any{"type": "Initialized"}}}
	if !untouched(old, nil, now) || untouched(old, seen, now) || untouched(young, nil, now) || untouched(deleting, nil, now) {
		t.Fatal("untouched classification is wrong")
	}
	if _, ok := operatorStalledIssue(nil); ok {
		t.Fatal("no stalled CRs must report nothing")
	}
	iss, ok := operatorStalledIssue([]string{"f", "e", "d", "c", "b", "a"})
	if !ok || iss.Severity != SeverityCritical || !strings.Contains(iss.Detail, "a, b, c, d, e and 1 more") {
		t.Fatalf("%+v", iss)
	}
}

func TestS3InitPending(t *testing.T) {
	t.Parallel()
	now := time.Now()
	job := func(name string, age time.Duration, done bool) *batchv1.Job {
		j := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", CreationTimestamp: metav1.NewTime(now.Add(-age)),
			Labels: map[string]string{"kuso.sislelabs.com/addon": "p-store", "kuso.sislelabs.com/project": "p"}}}
		if done {
			j.Status.CompletionTime = &metav1.Time{Time: now}
		}
		return j
	}
	got := s3InitPending([]*batchv1.Job{job("done", time.Hour, true), job("new", time.Minute, false), job("stuck", time.Hour, false)}, now)
	if len(got) != 1 || got[0].Resource != "p-store" || got[0].Project != "p" || !strings.Contains(got[0].Detail, "stuck") {
		t.Fatalf("%+v", got)
	}
}
