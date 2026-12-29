package backuphealth

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A genuinely old success must still read stale, or the fix would have
// replaced a stuck-red banner with a stuck-green one.
func TestComputeStaleWhenCronJobSuccessIsOld(t *testing.T) {
	t.Parallel()
	const ns = "kuso"
	old := metav1.NewTime(time.Now().Add(-(StaleAfter + time.Hour)))

	cs := kubefake.NewSimpleClientset(
		cpBackupSecret(ns), cpKeySecret(ns),
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: ns},
			Spec:       batchv1.CronJobSpec{Schedule: "0 23 * * *"},
			Status:     batchv1.CronJobStatus{LastSuccessfulTime: &old},
		},
	)

	got := Compute(context.Background(), &kube.Client{Clientset: cs}, ns)

	if !got.Stale {
		t.Errorf("Stale = false for a success older than StaleAfter (%v); detail=%q", StaleAfter, got.Detail)
	}
	if got.Healthy {
		t.Error("Healthy = true despite a stale backup")
	}
}

// A CronJob that has never succeeded has no lastSuccessfulTime at all —
// that must read stale rather than falling through to "no news is good
// news".
func TestComputeStaleWhenNeverSucceeded(t *testing.T) {
	t.Parallel()
	const ns = "kuso"
	cs := kubefake.NewSimpleClientset(
		cpBackupSecret(ns), cpKeySecret(ns),
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: ns},
			Spec:       batchv1.CronJobSpec{Schedule: "0 23 * * *"},
		},
	)

	got := Compute(context.Background(), &kube.Client{Clientset: cs}, ns)

	if !got.Stale {
		t.Error("Stale = false for a CronJob that has never succeeded")
	}
}

// With no Secret the CronJob exits 0 every night and stamps a success. That
// success says nothing about a Secret created afterwards.
func TestComputeIgnoresSuccessOlderThanSecret(t *testing.T) {
	t.Parallel()
	const ns = "kuso"
	before := metav1.NewTime(time.Now().Add(-2 * time.Hour))
	sec := cpBackupSecret(ns)
	sec.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: cronJobName, Namespace: ns},
		Status:     batchv1.CronJobStatus{LastSuccessfulTime: &before},
	}
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "j", Namespace: ns, Labels: map[string]string{"app.kubernetes.io/name": "kuso-postgres-backup"}},
		Status:     batchv1.JobStatus{Succeeded: 1, CompletionTime: &before},
	}
	got := Compute(context.Background(), &kube.Client{Clientset: kubefake.NewSimpleClientset(sec, cpKeySecret(ns), cj, job)}, ns)
	if got.Healthy || !got.Stale || got.LastSuccessAt != "" {
		t.Errorf("healthy=%v stale=%v lastSuccess=%q, want an unproven backup", got.Healthy, got.Stale, got.LastSuccessAt)
	}
}
