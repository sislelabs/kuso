package vulnscan

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addonop"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// A restart would leave a restore half applied: neither the night's roll nor
// Update now starts one.
func TestAddonUpdater_WaitsForARestore(t *testing.T) {
	t.Parallel()
	d := openDB(t)
	ctx := context.Background()
	store := &fakeAddons{addons: []kube.KusoAddon{testAddon()}}
	cs := fake.NewClientset(&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "kuso-shop", Labels: map[string]string{
		"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": "shop-db"}}})
	now := time.Date(2026, 11, 9, 3, 10, 0, 0, time.UTC)
	u := &AddonUpdater{
		DB: d, Addons: store, Resolver: fakeResolver{newDigest}, Now: func() time.Time { return now }, Launch: func(func()) { t.Error("a rollout was started") },
		Cluster: fakeCluster{pods: []corev1.Pod{addonPod("db-0", "StatefulSet", "postgres:16", oldDigest, nil)}}, Kube: cs, Namespace: "kuso",
	}
	if _, err := u.UpdateNow(ctx, store.addons[0]); !errors.Is(err, addonop.ErrBusy) {
		t.Errorf("UpdateNow = %v, want busy", err)
	}
	settings := db.DefaultVulnScanSettings()
	settings.AutoUpdateAddons, settings.NightlyHourUTC = true, 3
	scanWith(t, d, oldDigest, 5)
	scanWith(t, d, newDigest, 0)
	for range 2 {
		if err := u.Tick(ctx, settings); err != nil {
			t.Fatal(err)
		}
		now = now.AddDate(0, 0, 4)
	}
	st, err := AddonUpdateStateFor(ctx, d, store.addons[0])
	if err != nil || st == nil || st.Status != UpdateReady || !strings.Contains(st.Message, "restore") || len(store.pins) != 0 {
		t.Fatalf("state %+v, pins %v, err %v", st, store.pins, err)
	}
	// Over: the next tick rolls, and holds the addon for as long as it takes.
	if err := cs.BatchV1().Jobs("kuso-shop").Delete(ctx, "r", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	started := false
	u.Launch = func(func()) { started = true }
	if err := u.Tick(ctx, settings); err != nil || !started {
		t.Fatalf("started %t, err %v", started, err)
	}
	if _, err := u.guard().Begin(ctx, "kuso-shop", "shop-db", addonop.Restore, time.Minute); !errors.Is(err, addonop.ErrBusy) {
		t.Errorf("restore during the roll: %v", err)
	}
}
