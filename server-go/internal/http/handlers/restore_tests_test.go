package handlers

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

func TestRestoreTestOrder(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	row := func(addon string) backuphealth.AddonBackupStatus {
		return backuphealth.AddonBackupStatus{Project: "p", Addon: addon, Covered: true, LastSuccessAt: "2026-12-29T03:00:00Z"}
	}
	uncovered, none, tenant := row("uncovered"), row("no-backup-yet"), row("tenant")
	uncovered.Covered, none.LastSuccessAt = false, ""
	tenant.Covered, tenant.InstanceShared = false, true
	latest := []db.RestoreTest{
		{Project: "p", Addon: "week", StartedAt: now.Add(-7 * 24 * time.Hour)},
		{Project: "p", Addon: "month", StartedAt: now.Add(-30 * 24 * time.Hour)},
		{Project: "p", Addon: "tonight", StartedAt: now.Add(-time.Hour)},
	}
	var got []string
	for _, r := range restoreTestOrder([]backuphealth.AddonBackupStatus{row("week"), uncovered, none, row("tonight"), tenant, row("month")}, latest, now) {
		got = append(got, r.Addon)
	}
	if want := "[tenant month week]"; len(got) != 3 || got[0] != "tenant" || got[1] != "month" || got[2] != "week" {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

// A copy that fills a node's disk takes the live databases on it down.
func TestRestoreTestNode_LeavesRoom(t *testing.T) {
	t.Parallel()
	const gi = int64(1 << 30)
	node := func(name string, cordoned bool) corev1.Node {
		return corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.NodeSpec{Unschedulable: cordoned},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
				Allocatable: corev1.ResourceList{"cpu": resource.MustParse("2"), "memory": resource.MustParse("8Gi")}}}
	}
	at := time.Now()
	nodes := []corev1.Node{node("a", false), node("b", false), node("cordoned", true), node("unmeasured", false)}
	metric := func(node string, ago time.Duration, avail, disk, mem int64) db.NodeMetric {
		return db.NodeMetric{Node: node, Ts: at.Add(-ago), DiskAvailBytes: avail * gi, DiskCapacityBytes: disk * gi, MemUsedBytes: mem * gi, MemCapacityBytes: 8 * gi}
	}
	metrics := []db.NodeMetric{
		metric("a", 0, 40, 100, 3), metric("b", 0, 60, 200, 5), metric("b", time.Minute, 190, 200, 1), metric("cordoned", 0, 190, 200, 1),
	}
	reserved := map[string]kube.PodRequests{"a": {CPUMilli: 1500, MemBytes: 5 * gi}, "b": {CPUMilli: 1000, MemBytes: 4 * gi}}
	onA, onB := &kube.KusoPlacement{Nodes: []string{"a"}}, &kube.KusoPlacement{Nodes: []string{"b"}}
	for _, c := range []struct {
		name       string
		load       nodeLoad
		p          *kube.KusoPlacement
		want, skip string
	}{
		{"most free disk", nodeLoad{10 * gi, 250, gi, 2 * gi}, nil, "b", ""},
		{"placement", nodeLoad{10 * gi, 250, gi, 2 * gi}, onA, "a", ""},
		{"disk", nodeLoad{20*gi + 1, 250, gi, 2 * gi}, nil, "", "of disk"},
		{"only a has the memory", nodeLoad{10 * gi, 250, gi, 4 * gi}, nil, "a", ""},
		{"only b has the CPU", nodeLoad{10 * gi, 500, gi, 2 * gi}, nil, "b", ""},
		{"reserved CPU", nodeLoad{10 * gi, 500, gi, 2 * gi}, onA, "", "reserves 500m CPU, 1500m of 2000m"},
		{"reserved memory", nodeLoad{10 * gi, 100, 4 * gi, 4 * gi}, onA, "", "reserves 4096.0 MB of memory"},
		{"memory in use", nodeLoad{10 * gi, 100, gi, 4 * gi}, onB, "", "may use 4096.0 MB"},
		{"unmeasured", nodeLoad{gi, 1, 1, 1}, &kube.KusoPlacement{Nodes: []string{"unmeasured"}}, "", "isn't known"},
		{"cordoned", nodeLoad{gi, 1, 1, 1}, &kube.KusoPlacement{Nodes: []string{"cordoned"}}, "", "no ready node"},
	} {
		got, skip := restoreTestNode(nodes, metrics, reserved, c.p, c.load)
		if got != c.want || !strings.Contains(skip, c.skip) || (skip == "") != (c.skip == "") {
			t.Errorf("%s: node %q, skipped for %q; want %q, %q", c.name, got, skip, c.want, c.skip)
		}
	}
}

// What the chart gives an addon of each size.
func TestCopyLoad(t *testing.T) {
	const mi = int64(1 << 20)
	for _, c := range []struct {
		kind, size string
		res        map[string]any
		want       nodeLoad
	}{
		{"redis", "tiny", nil, nodeLoad{1, 50, 96 * mi, 1024 * mi}},
		{"mysql", "large", nil, nodeLoad{1, 500, 1024 * mi, 4096 * mi}},
		{"mysql", "", map[string]any{"requests": map[string]any{"cpu": "1", "memory": "2Gi"}, "limits": map[string]any{"memory": "3Gi"}}, nodeLoad{1, 1000, 2048 * mi, 3072 * mi}},
	} {
		if got := copyLoad(c.kind, c.size, c.res, 1); got != c.want {
			t.Errorf("%s %s: %+v, want %+v", c.kind, c.size, got, c.want)
		}
	}
}

func TestShrunkBackup(t *testing.T) {
	t.Parallel()
	const mb = int64(1 << 20)
	list := func(sizes ...int64) (out []BackupObject) {
		for i, s := range sizes {
			when := time.Date(2026, 12, 29-i, 3, 0, 0, 0, time.UTC)
			out = append(out, BackupObject{Key: "p/db/" + when.Format("20060102T150405Z") + ".sql.gz", Size: s, When: when})
		}
		return out
	}
	withCopy := append(list(2*mb), list(0, 30*mb)[1:]...)
	withCopy[1].Kind = preRestoreKind
	perDB := list(2*mb, 30*mb)
	perDB[1].Key = "p/db/20261228T030000Z.db-other.sql.gz"
	for _, c := range []struct {
		name  string
		items []BackupObject
		want  int64
	}{
		{"emptied last night", list(2*mb, 30*mb, 29*mb), 30 * mb},
		{"emptied three nights ago", list(2*mb, 2*mb, 2*mb, 30*mb), 30 * mb},
		{"half is normal", list(15*mb, 30*mb), 0},
		{"small ones swing", list(1*mb, 9*mb), 0},
		{"size unknown", list(0, 30*mb), 0},
		{"pre-restore copies don't count", withCopy, 0},
		{"another database's dump doesn't count", perDB, 0},
	} {
		if got, ok := shrunkBackup(c.items); ok != (c.want > 0) || ok && got.WasBytes != c.want {
			t.Errorf("%s: %v %+v, want %d", c.name, ok, got, c.want)
		}
	}
}

// One test from start to end: a copy of the addon, a restore into it, the
// result kept and the copy gone.
func TestRestoreTester_RestoresIntoACopyAndDeletesIt(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := t.Context()
	obj := func(gvr schema.GroupVersionResource, kind string, v any) *unstructured.Unstructured {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(v)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		return u
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList", kube.GVRCrons: "KusoCronList", addons.GVRCNPGCluster: "ClusterList",
		kube.GVRKuso: "KusoList", kube.GVRBuilds: "KusoBuildList", kube.GVRRuns: "KusoRunList", // the cache lists these too
	})
	labels := map[string]string{kube.LabelProject: "shop"}
	src := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "shop-cache", Namespace: "kuso", Labels: labels},
		Spec: kube.KusoAddonSpec{Project: "shop", Kind: "redis", HA: true, Size: "small", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}}}
	for gvr, u := range map[schema.GroupVersionResource]*unstructured.Unstructured{
		kube.GVRProjects: obj(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "kuso"}}),
		kube.GVRAddons:   obj(kube.GVRAddons, "KusoAddon", src),
	} {
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	night := time.Date(2026, 12, 29, 5, 0, 0, 0, time.UTC)
	cs := fake.NewClientset(&batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "shop-cache-backup", Namespace: "kuso", Labels: labels},
		Status: batchv1.CronJobStatus{LastSuccessfulTime: &metav1.Time{Time: night.Add(-2 * time.Hour)}}}, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{"cpu": resource.MustParse("4"), "memory": resource.MustParse("8Gi")}, Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}})
	k := &kube.Client{Clientset: cs, Dynamic: dyn}
	k.Cache = kube.NewCache(k)
	k.Cache.Start()
	t.Cleanup(k.Cache.Stop)
	if !k.Cache.WaitForSync(ctx) {
		t.Fatal("cache never synced")
	}
	if err := d.InsertNodeMetric(ctx, db.NodeMetric{Node: "n1", Ts: time.Now(), DiskAvailBytes: 90 << 30, DiskCapacityBytes: 100 << 30, MemUsedBytes: 1 << 30, MemCapacityBytes: 8 << 30}); err != nil {
		t.Fatal(err)
	}
	svc := addons.New(k, "kuso")
	var asked RestoreRequest
	s := &RestoreTester{
		Backups: &BackupsHandler{Kube: k, DB: d, Addons: svc, Namespace: "kuso", Logger: slog.New(slog.DiscardHandler)},
		Logger:  slog.New(slog.DiscardHandler),
		list: func(context.Context, string, string) ([]BackupObject, error) {
			return []BackupObject{{Key: "shop/shop-cache/20261229T030000Z.rdb.gz", Size: 1 << 20}}, nil
		},
		restore: func(_ context.Context, _, _ string, req RestoreRequest) (string, error) {
			asked = req
			return "the-job", nil
		},
	}
	// Off until somebody turns it on, also on an upgraded instance.
	s.now = func() time.Time { return night }
	s.sizesRead = s.now()
	if err := s.tick(ctx); err != nil {
		t.Fatal(err)
	}
	if l, err := d.LatestRestoreTests(ctx); err != nil || len(l) != 0 {
		t.Fatalf("a test ran without being turned on: %+v, %v", l, err)
	}
	if err := d.SetRestoreTests(ctx, true, "ada"); err != nil {
		t.Fatal(err)
	}
	if err := s.tick(ctx); err != nil {
		t.Fatal(err)
	}
	running := func() db.RestoreTest {
		t.Helper()
		l, err := d.LatestRestoreTests(ctx)
		if err != nil || len(l) != 1 {
			t.Fatalf("tests = %+v, %v", l, err)
		}
		return l[0]
	}
	step := func() db.RestoreTest {
		t.Helper()
		r := running()
		if err := s.advance(ctx, &r, time.Now()); err != nil {
			t.Fatal(err)
		}
		return running()
	}
	r := running()
	cp, err := svc.GetOwned(ctx, "shop", r.Copy)
	if err != nil {
		t.Fatal(err)
	}
	if cp.Spec.Kind != "redis" || cp.Spec.HA || cp.Labels[kube.LabelEnv] != kube.RehearsalScope || len(cp.Spec.Placement.Nodes) != 1 {
		t.Fatalf("copy = %+v %v", cp.Spec, cp.Labels)
	}
	if r = step(); r.Job != "" {
		t.Fatal("restored into a copy that isn't up")
	}
	_, e1 := cs.CoreV1().Secrets("kuso").Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: cp.Name + "-conn"}}, metav1.CreateOptions{})
	_, e2 := cs.AppsV1().StatefulSets("kuso").Create(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: cp.Name}, Status: appsv1.StatefulSetStatus{ReadyReplicas: 1}}, metav1.CreateOptions{})
	_, e3 := cs.BatchV1().Jobs("kuso").Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "the-job"},
		Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Message: "bad dump"}}}}, metav1.CreateOptions{})
	if e1 != nil || e2 != nil || e3 != nil {
		t.Fatal(e1, e2, e3)
	}
	if r = step(); r.Job != "the-job" || asked.Into != r.Copy || asked.Confirm != r.Copy || !asked.SkipSnapshot {
		t.Fatalf("restore asked for %+v, test %+v", asked, r)
	}
	if r = step(); r.Status != db.RestoreTestFailed || r.Message == "" || r.FinishedAt.IsZero() {
		t.Fatalf("after the job failed: %+v", r)
	}
	if _, err := svc.GetOwned(ctx, "shop", r.Copy); err == nil {
		t.Error("the copy is still there")
	}
	if left, _ := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{}); len(left.Items) != 0 {
		t.Errorf("the copy's Secret is still there")
	}
}

func TestRestoreTestVersion(t *testing.T) {
	for name, c := range map[string]struct {
		spec kube.KusoAddonSpec
		want string
	}{
		"own server":    {kube.KusoAddonSpec{Version: "16"}, "16"},
		"shared server": {kube.KusoAddonSpec{Version: "15", UseInstanceAddon: "shared"}, ""},
		"external":      {kube.KusoAddonSpec{Version: "15", External: &kube.KusoAddonExternal{SecretName: "x"}}, ""},
	} {
		if got := restoreTestVersion(c.spec); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
