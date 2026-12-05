package handlers

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/reconcilehealth"
	"kuso/server/internal/serverstate"
)

// The health report must name a control-plane database outage: the scan
// reads the cluster and can't see it, so `kuso health` listed drift and
// orphans while every DB-backed list came back empty.
func TestReconcileReport_NamesControlPlaneDBOutage(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList",
		kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
	})
	h := &ReconcileHealthHandler{
		Scanner: &reconcilehealth.Scanner{Kube: &kube.Client{Dynamic: dyn, Clientset: fake.NewClientset()}},
		Logger:  slog.New(slog.DiscardHandler),
	}
	report := func() reconcilehealth.Report {
		t.Helper()
		rec := httptest.NewRecorder()
		h.Report(rec, adminReq())
		if rec.Code != http.StatusOK {
			t.Fatalf("status %d: %s", rec.Code, rec.Body)
		}
		var rep reconcilehealth.Report
		if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	hasDB := func(rep reconcilehealth.Report) bool {
		for _, is := range rep.Issues {
			if is.Kind == reconcilehealth.KindControlPlaneDB {
				return is.Severity == reconcilehealth.SeverityCritical && rep.Critical > 0
			}
		}
		return false
	}

	t.Cleanup(func() { serverstate.SetDBUnavailable(false) })
	if rep := report(); hasDB(rep) {
		t.Fatalf("database up, report still names an outage: %+v", rep.Issues)
	}
	serverstate.SetDBUnavailable(true)
	if rep := report(); !hasDB(rep) {
		t.Fatalf("database down, report has no critical %s issue: %+v", reconcilehealth.KindControlPlaneDB, rep.Issues)
	}
}
