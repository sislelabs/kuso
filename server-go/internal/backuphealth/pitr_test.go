package backuphealth

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

func TestApplyPITR(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRAddons: "KusoAddonList", kube.GVRServices: "KusoServiceList"})
	for name, on := range map[string]bool{"p-on": true, "p-off": false, "p-err": true} {
		m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
			Spec:       kube.KusoAddonSpec{Project: "p", Kind: "postgres", Backup: &kube.KusoBackup{PITR: &kube.KusoBackupPITR{Enabled: on}}},
		})
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
		if err := dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	kc := &kube.Client{Dynamic: dyn}
	run := func(v pitr.Verdict) ([]AddonBackupStatus, bool) {
		rows := []AddonBackupStatus{
			{Addon: "p-on", Project: "p", Namespace: "kuso", Kind: "postgres", Healthy: true, Unprotected: true},
			{Addon: "p-off", Project: "p", Namespace: "kuso", Kind: "postgres", Healthy: true, Unprotected: true},
			{Addon: "p-err", Project: "p", Namespace: "kuso", Kind: "postgres", Healthy: true},
		}
		ok := applyPITR(context.Background(), kc, func(_ context.Context, _, _ string, a *kube.KusoAddon) (pitr.Verdict, error) {
			if a.Name == "p-err" {
				return pitr.Verdict{}, errors.New("bucket down")
			}
			return v, nil
		}, rows)
		return rows, ok
	}
	rows, ok := run(pitr.Verdict{State: pitr.StateBehind, Detail: "no WAL archived for 20m0s", LastArchivedAt: time.Now()})
	if !ok {
		t.Error("one unreadable archive must not make the whole sweep incomplete")
	}
	if rows[0].Healthy || rows[0].PITR == nil || rows[0].Unprotected || !rows[0].Covered {
		t.Errorf("behind row = %+v", rows[0])
	}
	if rows[1].PITR != nil || !rows[1].Healthy || !rows[1].Unprotected {
		t.Errorf("row without pitr changed: %+v", rows[1])
	}
	if rows[2].PITR == nil || rows[2].PITR.State != "unknown" || !rows[2].PITR.Unreadable {
		t.Errorf("unreadable row = %+v", rows[2])
	}
	if AddonsHealthy(rows) || AddonsWorstSeverity(rows) != "warn" {
		t.Errorf("rollup healthy=%t severity=%s", AddonsHealthy(rows), AddonsWorstSeverity(rows))
	}
	if rows, _ = run(pitr.Verdict{State: pitr.StateArchiving, Healthy: true}); !rows[0].Healthy || rows[0].Unprotected {
		t.Errorf("healthy row = %+v", rows[0])
	}
}
