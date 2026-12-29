package handlers

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	batchv1 "k8s.io/api/batch/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
	"kuso/server/internal/playbooks"
)

// A new addon whose nightly backup is scheduled but hasn't run was told to
// schedule one.
func TestNeedsBackups_ScheduledButNotRunYet(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList", kube.GVRServices: "KusoServiceList",
	})
	addon := func(project, name string, spec map[string]any) {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetGroupVersionKind(kube.GVRAddons.GroupVersion().WithKind("KusoAddon"))
		u.SetNamespace("kuso")
		u.SetName(project + "-" + name)
		u.SetLabels(map[string]string{kube.LabelProject: project})
		u.SetCreationTimestamp(metav1.Now())
		if err := dyn.Tracker().Create(kube.GVRAddons, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	nightly := map[string]any{"schedule": "0 3 * * *"}
	addon("shop", "db", map[string]any{"kind": "postgres", "backup": nightly})
	addon("shop", "bare", map[string]any{"kind": "postgres"})
	addon("shop", "tenant", map[string]any{"kind": "postgres", "useInstanceAddon": "pg"})
	addon("kuso-instance", "pg", map[string]any{"kind": "postgres", "backup": nightly})
	cron := func(name string) *batchv1.CronJob {
		return &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.Now()}}
	}
	cs := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso"}},
		cron("shop-db-backup"), cron("kuso-instance-pg-backup"))
	h := &ProjectsHandler{Kube: &kube.Client{Clientset: cs, Dynamic: dyn}, Namespace: "kuso", Logger: quietLogger()}
	items, err := h.needsBackups(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]needs.Item{}
	for _, it := range items {
		if it.Project == "shop" {
			got[it.Addon] = it
		}
	}
	db, bare := got["db"], got["bare"]
	if db.Severity != needs.Low || len(db.Fixes) != 1 || db.Fixes[0].Playbook != playbooks.RerunBackup {
		t.Errorf("scheduled, not run yet: %+v", db)
	}
	if bare.Severity != needs.Medium || len(bare.Fixes) != 1 || bare.Fixes[0].Playbook != "" {
		t.Errorf("never scheduled: %+v", bare)
	}
	if it, ok := got["tenant"]; ok {
		t.Errorf("a shared database's first nightly backup is not the project's to run: %+v", it)
	}
}
