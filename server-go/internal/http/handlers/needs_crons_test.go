package handlers

import (
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func cronJob(name, service, cr string, age time.Duration, failed bool) *batchv1.Job {
	cond := batchv1.JobComplete
	if failed {
		cond = batchv1.JobFailed
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
			Labels: map[string]string{cronLabel: cr, kube.LabelProject: "shop", kube.LabelService: service}},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: cond, Status: corev1.ConditionTrue}}},
	}
}

// A cron failing every run only ever reached the bell feed, one event per
// run; needs never listed it.
func TestCronStreakItems(t *testing.T) {
	t.Parallel()
	jobs := []*batchv1.Job{
		// shop/web nightly: ok, then three failures.
		cronJob("n0", "shop-web", "shop-web-nightly", 4*time.Hour, false),
		cronJob("n1", "shop-web", "shop-web-nightly", 3*time.Hour, true),
		cronJob("n2", "shop-web", "shop-web-nightly", 2*time.Hour, true),
		cronJob("n3", "shop-web", "shop-web-nightly", time.Hour, true),
		// project cron ping: two failures after a success, not yet a streak.
		cronJob("p0", "", "shop-ping", 3*time.Hour, false),
		cronJob("p1", "", "shop-ping", 2*time.Hour, true),
		cronJob("p2", "", "shop-ping", time.Hour, true),
		// project cron sync: failed, then recovered.
		cronJob("s1", "unknown", "shop-sync", 4*time.Hour, true),
		cronJob("s2", "unknown", "shop-sync", 3*time.Hour, true),
		cronJob("s3", "unknown", "shop-sync", 2*time.Hour, true),
		cronJob("s4", "unknown", "shop-sync", time.Hour, false),
	}
	items := cronStreakItems(jobs)
	if len(items) != 1 {
		t.Fatalf("items = %+v, want only nightly", items)
	}
	it := items[0]
	if it.Service != "web" || it.Episode != "n0" || it.Fixes[0].CLI != "kuso cron runs shop web nightly" {
		t.Fatalf("item = %+v fixes %+v", it, it.Fixes)
	}

	jobs = append(jobs, cronJob("p3", "", "shop-ping", 30*time.Minute, true))
	items = cronStreakItems(jobs)
	if len(items) != 2 || items[0].Fixes[0].CLI != "kuso cron runs shop ping" && items[1].Fixes[0].CLI != "kuso cron runs shop ping" {
		t.Fatalf("project cron streak: items = %+v", items)
	}
}
