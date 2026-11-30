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
