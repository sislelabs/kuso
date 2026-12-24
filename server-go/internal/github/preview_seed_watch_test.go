package github

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestSeedWatch_FailedJobIsReportedAfterARestart(t *testing.T) {
	t.Parallel()
	env := typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{
		Name: "alpha-web-pr-1", Namespace: "kuso", Annotations: map[string]string{AnnPreviewSeedPhase: "running"},
	}})
	d := newDispatcher(t, env)
	ctx := context.Background()
	// What the Job controller leaves when the pod's restarts ran out: one
	// failed pod and a condition.
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "seed", Namespace: "kuso", Labels: map[string]string{labelSeedEnv: "alpha-web-pr-1", "app.kubernetes.io/managed-by": seedJobManager}},
		Status: batchv1.JobStatus{Failed: 1, Conditions: []batchv1.JobCondition{
			{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "Job has reached the specified backoff limit"},
		}},
	}
	if _, err := d.Kube.Clientset.BatchV1().Jobs("kuso").Create(ctx, job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	d.ResumeSeedWatches(ctx)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if d.envSeedPhase(ctx, "kuso", "alpha-web-pr-1") == "failed" {
			got, err := d.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-pr-1")
			if err != nil || got.Annotations[AnnPreviewSeedError] != "Job has reached the specified backoff limit" {
				t.Fatalf("error = %q (%v)", got.Annotations[AnnPreviewSeedError], err)
			}
			return
		}
	}
	t.Fatalf("phase = %q, want failed", d.envSeedPhase(ctx, "kuso", "alpha-web-pr-1"))
}
