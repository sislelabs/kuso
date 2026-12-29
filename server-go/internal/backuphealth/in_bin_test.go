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
	"kuso/server/internal/pitr"
)

// The bin suspends an addon's backup CronJob and stops its database, which
// read as "Backups of X are failing" for the whole stay in the bin.
func TestComputeAddons_InBinIsNotFailing(t *testing.T) {
	t.Parallel()
	weekAgo := metav1.NewTime(time.Now().Add(-7 * 24 * time.Hour))
	suspended := true
	binned := addonCR(t, "a-pg", "a", kube.KusoAddonSpec{Kind: "postgres", Stopped: true,
		Backup: &kube.KusoBackup{Schedule: "0 3 * * *", PITR: &kube.KusoBackupPITR{Enabled: true}}})
	binned.SetAnnotations(map[string]string{kube.AnnInBin: "item-1"})
	kc := instanceKube(t, []*unstructured.Unstructured{binned},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso"}},
		&batchv1.CronJob{
			ObjectMeta: metav1.ObjectMeta{Name: "a-pg-backup", Namespace: "kuso", CreationTimestamp: weekAgo},
			Spec:       batchv1.CronJobSpec{Schedule: "0 3 * * *", Suspend: &suspended},
			Status:     batchv1.CronJobStatus{LastScheduleTime: &weekAgo, LastSuccessfulTime: &weekAgo},
		},
	)
	rows, complete := ComputeAddons(context.Background(), kc, "kuso")
	if !complete {
		t.Fatal("incomplete")
	}
	stopped := func(context.Context, string, string, *kube.KusoAddon) (pitr.Verdict, error) {
		return pitr.Verdict{State: "stalled", Healthy: false, Detail: "no WAL archived"}, nil
	}
	applyPITR(context.Background(), kc, stopped, rows)
	r := rowFor(t, rows, "a-pg")
	if !r.Healthy || r.Unprotected || !r.InBin || r.PITR != nil {
		t.Fatalf("binned addon row = %+v, want healthy, in bin, no PITR verdict", r)
	}
	if !AddonsHealthy(rows) {
		t.Fatal("rollup unhealthy over a binned addon")
	}
}

// The watcher pages on the same rows: no backup.failed while it's binned.
func TestTick_InBinAddonDoesNotAlert(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	kc, cs, _ := flakyCluster(t)
	u, err := kc.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Get(ctx, "p-pg", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u.SetAnnotations(map[string]string{kube.AnnInBin: "item-1"})
	if _, err := kc.Dynamic.Resource(kube.GVRAddons).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	w := newProcess(kc)
	w.tick(ctx)
	if got := persisted(t, cs); strings.Contains(got, "p-pg") {
		t.Fatalf("state = %q, want no alert for the binned addon", got)
	}
}
