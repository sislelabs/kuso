package backuphealth

import (
	"context"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

func scheduledVol(name string) map[string]any {
	return map[string]any{"name": name, "mountPath": "/" + name, "backup": map[string]any{"enabled": true, "schedule": "30 2 * * *"}}
}

func volumeObjects(cronStatus batchv1.CronJobStatus) map[string]runtime.Object {
	return map[string]runtime.Object{
		"s3":  &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso"}},
		"key": &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-production-volumes-backup-key", Namespace: "kuso"}},
		"pvc": &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "web-production-data", Namespace: "kuso", Labels: map[string]string{volbackup.LabelVolume: "data"}},
			Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound},
		},
		"cron": &batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: volbackup.CronJobName("web-production", "data"), Namespace: "kuso", Labels: map[string]string{volbackup.LabelRole: volbackup.RoleBackup}},
			Status:     cronStatus,
		},
	}
}

// Each missing piece of a scheduled volume backup must show, and only a
// working one is healthy.
func TestVolumeHealthTruth(t *testing.T) {
	t.Parallel()
	ago := func(d time.Duration) *metav1.Time { m := metav1.NewTime(time.Now().Add(-d)); return &m }
	ok := batchv1.CronJobStatus{LastScheduleTime: ago(8 * time.Hour), LastSuccessfulTime: ago(8 * time.Hour)}
	for _, c := range []struct {
		name                          string
		without                       string
		status                        batchv1.CronJobStatus
		healthy, unprotected, failing bool
		detail                        string
	}{
		{"working", "", ok, true, false, false, ""},
		{"pending first run", "", batchv1.CronJobStatus{}, true, true, false, "pending first backup"},
		{"last run failed", "", batchv1.CronJobStatus{LastScheduleTime: ago(20 * time.Hour), LastSuccessfulTime: ago(48 * time.Hour)}, false, false, true, "has not succeeded"},
		{"no storage", "s3", ok, false, true, true, "not configured"},
		{"no key", "key", ok, false, true, true, "key Secret"},
		{"not set up", "cron", ok, false, true, true, "not set up"},
		{"no disk yet", "pvc+cron", ok, true, true, false, "does not exist yet"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var objs []runtime.Object
			for k, o := range volumeObjects(c.status) {
				if !strings.Contains(c.without, k) {
					objs = append(objs, o)
				}
			}
			kc := fakeKube(t, svcCR("kuso", "web", map[string]any{"project": "alpha", "volumes": []any{scheduledVol("data")}}))
			kc.Clientset = kubefake.NewSimpleClientset(objs...)
			rows, complete := ComputeServiceVolumes(context.Background(), kc, "kuso")
			if !complete || len(rows) != 1 || len(rows[0].Items) != 1 {
				t.Fatalf("complete=%v rows=%+v", complete, rows)
			}
			v := rows[0].Items[0]
			if v.Healthy != c.healthy || v.Unprotected != c.unprotected || !strings.Contains(v.Detail, c.detail) {
				t.Errorf("healthy=%v unprotected=%v detail=%q, want %v %v %q", v.Healthy, v.Unprotected, v.Detail, c.healthy, c.unprotected, c.detail)
			}
			if rows[0].Healthy != c.healthy || ServiceVolumesHealthy(rows) != c.healthy {
				t.Errorf("rollup healthy = %v / %v, want %v", rows[0].Healthy, ServiceVolumesHealthy(rows), c.healthy)
			}
			if got := len(FailingVolumes(rows)) > 0; got != c.failing {
				t.Errorf("alerts = %v, want %v", got, c.failing)
			}
		})
	}
}

// Kubernetes refuses this schedule, so the CronJob is never made.
func TestVolumeHealth_InvalidScheduleIsReported(t *testing.T) {
	t.Parallel()
	v := scheduledVol("data")
	v["backup"].(map[string]any)["schedule"] = "0 25 * * *"
	kc := fakeKube(t, svcCR("kuso", "web", map[string]any{"project": "alpha", "volumes": []any{v}}))
	var objs []runtime.Object
	for k, o := range volumeObjects(batchv1.CronJobStatus{}) {
		if k != "cron" {
			objs = append(objs, o)
		}
	}
	kc.Clientset = kubefake.NewSimpleClientset(objs...)
	rows, _ := ComputeServiceVolumes(context.Background(), kc, "kuso")
	if got := rows[0].Items[0]; got.Healthy || !strings.Contains(got.Detail, "refuses the schedule") || len(FailingVolumes(rows)) != 1 {
		t.Errorf("status = %+v", got)
	}
}

// An environment clone has no schedule by design and doesn't turn the rollup
// red.
func TestVolumeHealth_CloneIsExempt(t *testing.T) {
	t.Parallel()
	clone := svcCR("kuso", "web-staging", map[string]any{"project": "alpha", "volumes": []any{vol("data", "/data")}})
	clone.SetLabels(map[string]string{kube.LabelEnv: "staging"})
	rows, complete := ComputeServiceVolumes(context.Background(), fakeKube(t, clone), "kuso")
	if !complete || len(rows) != 1 || !rows[0].Exempt || rows[0].Covered || rows[0].Healthy {
		t.Fatalf("rows = %+v", rows)
	}
	if !ServiceVolumesHealthy(rows) {
		t.Error("a clone must not turn the rollup red")
	}
}

// A backup that was turned on a moment ago is not an alert; one that is still
// missing on the next check is, and a broken schedule reaches the card.
func TestWatcher_VolumeAlerts(t *testing.T) {
	t.Parallel()
	w := &Watcher{}
	row := []VolumeBackupStatus{{Volume: "data", Service: "web", Scheduled: true, Pending: true, SecretPresent: true}}
	if got := w.settleVolumes(row); len(got) != 0 {
		t.Errorf("first tick alerted: %+v", got)
	}
	if got := w.settleVolumes(row); len(got) != 1 {
		t.Errorf("second tick did not alert: %+v", got)
	}
	ev := failedEvent(unhealthyReport{backupOK: true, gcOK: true, severity: "warn", failingVolumes: []VolumeBackupStatus{{Project: "alpha", Service: "alpha-web", Volume: "data", Detail: "last scheduled run has not succeeded"}}})
	if !strings.Contains(ev.Title, "Volume backups failing") || !strings.Contains(ev.Description, "volume data") {
		t.Errorf("event = %q / %q", ev.Title, ev.Description)
	}
}

// D-1: a volume whose scheduled copies keep seeing files change mid-copy has
// only possibly-torn backups, so it must not read healthy.
func TestVolumeHealth_TornCopies(t *testing.T) {
	t.Parallel()
	ago := func(d time.Duration) *metav1.Time { m := metav1.NewTime(time.Now().Add(-d)); return &m }
	controller := true
	run := func(name string, done time.Duration, consistency string) []runtime.Object {
		job := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "kuso", UID: types.UID(name),
				Labels:          map[string]string{volbackup.LabelRole: volbackup.RoleBackup, volbackup.LabelEnv: "web-production", volbackup.LabelVolume: "data"},
				OwnerReferences: []metav1.OwnerReference{{Kind: "CronJob", Name: volbackup.CronJobName("web-production", "data")}},
			},
			Status: batchv1.JobStatus{Succeeded: 1, StartTime: ago(done + time.Minute), CompletionTime: ago(done)},
		}
		msg := ""
		if consistency != "" {
			msg = "consistency=" + consistency + "\n"
		}
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name + "-pod", Namespace: "kuso",
				Labels:          map[string]string{volbackup.LabelRole: volbackup.RoleBackup},
				OwnerReferences: []metav1.OwnerReference{{Kind: "Job", Name: name, UID: job.UID, Controller: &controller}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded, ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "backup",
				State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Message: msg}},
			}}},
		}
		return []runtime.Object{job, pod}
	}
	status := batchv1.CronJobStatus{LastScheduleTime: ago(8 * time.Hour), LastSuccessfulTime: ago(8 * time.Hour)}
	for _, c := range []struct {
		name    string
		runs    [][]runtime.Object
		healthy bool
	}{
		{"two torn in a row", [][]runtime.Object{run("b2", 8*time.Hour, "changed"), run("b1", 32*time.Hour, "changed")}, false},
		{"newest clean", [][]runtime.Object{run("b2", 8*time.Hour, "stable"), run("b1", 32*time.Hour, "changed")}, true},
		{"one torn run so far", [][]runtime.Object{run("b1", 8*time.Hour, "changed")}, true},
		{"older image wrote nothing", [][]runtime.Object{run("b2", 8*time.Hour, ""), run("b1", 32*time.Hour, "")}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var objs []runtime.Object
			for _, o := range volumeObjects(status) {
				objs = append(objs, o)
			}
			for _, r := range c.runs {
				objs = append(objs, r...)
			}
			kc := fakeKube(t, svcCR("kuso", "web", map[string]any{"project": "alpha", "volumes": []any{scheduledVol("data")}}))
			kc.Clientset = kubefake.NewSimpleClientset(objs...)
			rows, complete := ComputeServiceVolumes(context.Background(), kc, "kuso")
			if !complete || len(rows) != 1 || len(rows[0].Items) != 1 {
				t.Fatalf("complete=%v rows=%+v", complete, rows)
			}
			v := rows[0].Items[0]
			if v.Healthy != c.healthy {
				t.Fatalf("healthy=%v detail=%q, want healthy=%v", v.Healthy, v.Detail, c.healthy)
			}
			if !c.healthy && (!strings.Contains(v.Detail, "torn") || !strings.Contains(v.Detail, "stopDuring") || len(FailingVolumes(rows)) != 1) {
				t.Errorf("detail=%q failing=%d, want a torn-copy alert naming stopDuring", v.Detail, len(FailingVolumes(rows)))
			}
		})
	}
}
