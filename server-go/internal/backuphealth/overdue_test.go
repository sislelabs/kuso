package backuphealth

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// A missed run doesn't move lastScheduleTime past startingDeadlineSeconds,
// so "nothing succeeded since the last schedule" never noticed one.
func TestJudgeCronJob_MissedRuns(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	day := 24 * time.Hour
	for _, c := range []struct {
		name            string
		schedule        string
		created, lastOK time.Duration // ago; 0 = never
		want            string        // "" = healthy
	}{
		{"last run a month ago", "0 3 * * *", 90 * day, 30 * day, "no scheduled backup has succeeded since"},
		{"never ran in 60 days", "0 3 * * *", 60 * day, 0, "has run since the schedule was set"},
		{"new today", "0 3 * * *", 5 * time.Hour, 0, ""},
		{"ran last night", "0 3 * * *", 90 * day, 9 * time.Hour, ""},
		{"one night missed", "0 3 * * *", 90 * day, 33 * time.Hour, "every 1d"},
		{"just before the next run", "0 3 * * *", 90 * day, 24 * time.Hour, ""},
		{"controller in another time zone", "0 3 * * *", 90 * day, 23*time.Hour + 30*time.Minute, ""},
		{"weekly, six days old", "0 3 * * 0", 90 * day, 6 * day, ""},
		{"weekly, nine days old", "0 3 * * 0", 90 * day, 9 * day, "every 7d"},
		{"weekdays, over the weekend", "0 3 * * 1-5", 90 * day, 77 * time.Hour, ""},
		{"first and fifteenth, sixteen days old", "0 3 1,15 * *", 90 * day, 15*day + 8*time.Hour, ""},
		{"monthly, thirty days old", "0 3 1 * *", 90 * day, 29 * day, ""},
		{"office hours, overnight", "*/5 8-18 * * *", 90 * day, 17 * time.Hour, ""},
		{"office hours, two days", "*/5 8-18 * * *", 90 * day, 40 * time.Hour, "due every"},
		{"unparseable", "@every 1h", 90 * day, 30 * day, ""},
	} {
		cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "a-pg-backup", CreationTimestamp: metav1.NewTime(now.Add(-c.created))}}
		cj.Spec.Schedule = c.schedule
		if c.lastOK > 0 {
			at := metav1.NewTime(now.Add(-c.lastOK))
			cj.Status.LastScheduleTime, cj.Status.LastSuccessfulTime = &at, &at
		}
		v := judgeCronJob(cj, nil, now)
		if (c.want == "") != (v.problem == "") || !strings.Contains(v.problem, c.want) {
			t.Errorf("%s: problem = %q, want %q", c.name, v.problem, c.want)
		}
		if v.everSucceeded != (c.lastOK > 0) {
			t.Errorf("%s: everSucceeded = %v", c.name, v.everSucceeded)
		}
	}
}

func TestStaleAfter_FollowsTheSchedule(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for spec, want := range map[string]time.Duration{
		"0 3 * * *": StaleAfter,
		"0 * * * *": 4 * time.Hour,
		"0 3 * * 0": 14*24*time.Hour + 2*time.Hour,
		"nonsense":  StaleAfter,
	} {
		if got := staleAfter(spec, now, staleSlack, StaleAfter); got != want {
			t.Errorf("%s: %s, want %s", spec, got, want)
		}
	}
	if got := staleAfter("0 4 * * 0", now, registryGCSlack, registryGCStaleAfter); got != registryGCStaleAfter {
		t.Errorf("weekly registry GC: %s, want %s", got, registryGCStaleAfter)
	}
}

func TestComputeAddons_OverdueAndPending(t *testing.T) {
	t.Parallel()
	monthAgo := metav1.NewTime(time.Now().Add(-30 * 24 * time.Hour))
	kc := instanceKube(t, []*unstructured.Unstructured{
		addonCR(t, "a-old", "a", kube.KusoAddonSpec{Kind: "postgres", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}}),
		addonCR(t, "a-never", "a", kube.KusoAddonSpec{Kind: "postgres", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}}),
		addonCR(t, "a-new", "a", kube.KusoAddonSpec{Kind: "postgres", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}}),
	},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso"}},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "a-old-backup", Namespace: "kuso", CreationTimestamp: monthAgo},
			Spec:       batchv1.CronJobSpec{Schedule: "0 3 * * *"},
			Status:     batchv1.CronJobStatus{LastScheduleTime: &monthAgo, LastSuccessfulTime: &monthAgo},
		},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "a-never-backup", Namespace: "kuso", CreationTimestamp: monthAgo},
			Spec:       batchv1.CronJobSpec{Schedule: "0 3 * * *"},
		},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "a-new-backup", Namespace: "kuso", CreationTimestamp: metav1.Now()},
			Spec:       batchv1.CronJobSpec{Schedule: "0 3 * * *"},
		},
	)
	rows, _ := ComputeAddons(context.Background(), kc, "kuso")
	if r := rowFor(t, rows, "a-old"); r.Healthy || r.Unprotected {
		t.Errorf("a-old: %+v, want unhealthy", r)
	}
	if r := rowFor(t, rows, "a-never"); r.Healthy || !r.Unprotected {
		t.Errorf("a-never: %+v, want unhealthy and unprotected", r)
	}
	if r := rowFor(t, rows, "a-new"); !r.Healthy || !r.Unprotected || r.Detail != "pending first backup" {
		t.Errorf("a-new: %+v, want pending", r)
	}
}
