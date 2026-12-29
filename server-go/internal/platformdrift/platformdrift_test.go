package platformdrift

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/version"
)

func client(objs ...interface {
	metav1.Object
}) *kube.Client {
	cs := fake.NewSimpleClientset()
	ctx := context.Background()
	for _, o := range objs {
		switch t := o.(type) {
		case *batchv1.CronJob:
			_, _ = cs.BatchV1().CronJobs(t.Namespace).Create(ctx, t, metav1.CreateOptions{})
		case *appsv1.Deployment:
			_, _ = cs.AppsV1().Deployments(t.Namespace).Create(ctx, t, metav1.CreateOptions{})
		case *corev1.Pod:
			_, _ = cs.CoreV1().Pods(t.Namespace).Create(ctx, t, metav1.CreateOptions{})
		case *rbacv1.ClusterRole:
			_, _ = cs.RbacV1().ClusterRoles().Create(ctx, t, metav1.CreateOptions{})
		case *corev1.ConfigMap:
			_, _ = cs.CoreV1().ConfigMaps(t.Namespace).Create(ctx, t, metav1.CreateOptions{})
		}
	}
	return &kube.Client{Clientset: cs}
}

// decode reads the kind/name document of a manifest into out, stamped the
// way `kubectl apply` leaves it.
func decode(t *testing.T, raw []byte, kind, name string, out metav1.Object) {
	t.Helper()
	dec := utilyaml.NewYAMLOrJSONDecoder(strings.NewReader(string(raw)), 4096)
	for {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatalf("%s/%s not found: %v", kind, name, err)
		}
		meta, _ := m["metadata"].(map[string]any)
		if m["kind"] != kind || meta["name"] != name {
			continue
		}
		j, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(j, out); err != nil {
			t.Fatal(err)
		}
		out.SetAnnotations(map[string]string{lastApplied: string(j)})
		return
	}
}

func oldBackup(t *testing.T) *batchv1.CronJob {
	t.Helper()
	raw, err := os.ReadFile("testdata/postgres-backup-v0.43.1.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cj batchv1.CronJob
	decode(t, raw, "CronJob", backupCronJob, &cj)
	return &cj
}

func shippedBackup(t *testing.T) *batchv1.CronJob {
	t.Helper()
	raw, err := os.ReadFile("../../../deploy/postgres-backup.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cj batchv1.CronJob
	decode(t, raw, "CronJob", backupCronJob, &cj)
	return &cj
}

func getBackup(t *testing.T, kc *kube.Client) *batchv1.CronJob {
	t.Helper()
	cj, err := kc.Clientset.BatchV1().CronJobs("kuso").Get(context.Background(), backupCronJob, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return cj
}

// An install older than v0.44 that only ever used `kuso upgrade` kept
// uploading plaintext dumps, and health called it healthy.
func TestDeliverBackupCronJob_UpdatesOldInstallAndKeepsTuning(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := oldBackup(t)
	suspend := true
	live.Spec.Schedule = "0 4 * * *"
	live.Spec.Suspend = &suspend
	pod := &live.Spec.JobTemplate.Spec.Template.Spec
	pod.NodeSelector = map[string]string{"disk": "fast"}
	pod.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}
	pod.InitContainers[0].Resources.Limits[corev1.ResourceMemory] = resource.MustParse("2Gi")
	pod.InitContainers[0].Image += "@sha256:" + strings.Repeat("a", 64)
	pod.InitContainers[0].Env = append(pod.InitContainers[0].Env, corev1.EnvVar{Name: "EXTRA", Value: "1"})
	// install.sh pinned the image before applying, so the base has it too.
	live.Annotations[lastApplied] = strings.Replace(live.Annotations[lastApplied],
		`"postgres:16-bookworm"`, `"`+pod.InitContainers[0].Image+`"`, 1)
	kc := client(live)

	if it, ok := BackupCronJob(ctx, kc, "kuso"); !ok || it.State != StateOutdated {
		t.Fatalf("before: %+v ok=%v, want outdated", it, ok)
	}
	changed, err := DeliverBackupCronJob(ctx, kc, "kuso")
	if err != nil || !changed {
		t.Fatalf("deliver = %v, %v", changed, err)
	}
	got := getBackup(t, kc)
	want := shippedBackup(t)
	gp, wp := got.Spec.JobTemplate.Spec.Template.Spec, want.Spec.JobTemplate.Spec.Template.Spec
	if gp.InitContainers[0].Args[0] != wp.InitContainers[0].Args[0] || gp.Containers[0].Args[0] != wp.Containers[0].Args[0] {
		t.Fatal("scripts are not the shipped ones")
	}
	env := map[string]bool{}
	for _, e := range gp.InitContainers[0].Env {
		env[e.Name] = true
	}
	if !env["BACKUP_ENCRYPTION_KEY"] || !env["EXTRA"] {
		t.Errorf("dump env = %v, want the new key and the operator's own", env)
	}
	if got.Spec.Schedule != "0 4 * * *" || got.Spec.Suspend == nil || !*got.Spec.Suspend {
		t.Errorf("schedule/suspend reset: %q %v", got.Spec.Schedule, got.Spec.Suspend)
	}
	if gp.NodeSelector["disk"] != "fast" || len(gp.NodeSelector) != 1 || gp.Affinity == nil {
		t.Errorf("placement reset: %v %v", gp.NodeSelector, gp.Affinity)
	}
	if m := gp.InitContainers[0].Resources.Limits[corev1.ResourceMemory]; m.String() != "2Gi" {
		t.Errorf("memory limit reset to %s", m.String())
	}
	if !strings.Contains(gp.InitContainers[0].Image, "@sha256:") {
		t.Errorf("image digest pin lost: %s", gp.InitContainers[0].Image)
	}
	if it, _ := BackupCronJob(ctx, kc, "kuso"); it.State != StateCurrent {
		t.Errorf("after: %+v, want current", it)
	}
	if changed, err := DeliverBackupCronJob(ctx, kc, "kuso"); err != nil || changed {
		t.Errorf("second run = %v, %v; want no change", changed, err)
	}
}

// kuso's own images look alike, but the updater rolls only two of them.
func TestDeliverBackupCronJob_NewBackupImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	want := shippedBackup(t).Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Image
	old := "ghcr.io/sislelabs/kuso-backup:v0.59.0@sha256:" + strings.Repeat("a", 64)
	raw, err := os.ReadFile("../../../deploy/postgres-backup.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var live batchv1.CronJob
	decode(t, []byte(strings.ReplaceAll(string(raw), want, old)), "CronJob", backupCronJob, &live)
	kc := client(&live)
	if it, _ := BackupCronJob(ctx, kc, "kuso"); it.State != StateOutdated {
		t.Errorf("item = %+v, want outdated", it)
	}
	if changed, err := DeliverBackupCronJob(ctx, kc, "kuso"); err != nil || !changed {
		t.Fatalf("deliver = %v, %v", changed, err)
	}
	if got := getBackup(t, kc).Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Image; got != want {
		t.Errorf("image = %s, want %s", got, want)
	}
}

func TestDeliverBackupCronJob_LeavesHandEditedScriptAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := oldBackup(t)
	live.Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Args[0] = "my own dump"
	kc := client(live)
	changed, err := DeliverBackupCronJob(ctx, kc, "kuso")
	if changed || err == nil || !strings.Contains(err.Error(), "edited by hand") {
		t.Fatalf("deliver = %v, %v", changed, err)
	}
	if getBackup(t, kc).Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Args[0] != "my own dump" {
		t.Fatal("a hand-edited script was overwritten")
	}
	if it, _ := BackupCronJob(ctx, kc, "kuso"); it.State == StateCurrent {
		t.Errorf("item = %+v, must not read as current", it)
	}
}

func TestDeliverBackupCronJob_NoMergeBaseOrNotInstalled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := oldBackup(t)
	live.Annotations = nil
	kc := client(live)
	if changed, err := DeliverBackupCronJob(ctx, kc, "kuso"); changed || err == nil {
		t.Errorf("no last-applied: deliver = %v, %v; want a refusal", changed, err)
	}
	if it, _ := BackupCronJob(ctx, kc, "kuso"); it.State != StateOutdated {
		t.Errorf("no last-applied: %+v, want outdated", it)
	}
	kc = client()
	if changed, err := DeliverBackupCronJob(ctx, kc, "kuso"); changed || err != nil {
		t.Errorf("not installed: deliver = %v, %v", changed, err)
	}
	if _, err := kc.Clientset.BatchV1().CronJobs("kuso").Get(ctx, backupCronJob, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Error("a missing CronJob was created")
	}
}

func prometheus(t *testing.T) *appsv1.Deployment {
	t.Helper()
	raw, err := os.ReadFile("../../../deploy/prometheus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var d appsv1.Deployment
	decode(t, raw, "Deployment", "kuso-prometheus", &d)
	return &d
}

func itemState(t *testing.T, kc *kube.Client, kind, name string) (State, []string) {
	t.Helper()
	items, err := Check(context.Background(), kc, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.Kind == kind && it.Name == name {
			return it.State, it.Fields
		}
	}
	return "", nil
}

func TestCheck_Deployment(t *testing.T) {
	fresh := prometheus(t)
	if st, f := itemState(t, client(fresh), "Deployment", "kuso-prometheus"); st != StateCurrent {
		t.Fatalf("freshly applied: %s %v", st, f)
	}

	// Edits to fields this release doesn't change are not drift.
	tuned := prometheus(t)
	c := &tuned.Spec.Template.Spec.Containers[0]
	c.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("8Gi")
	c.Args = append(c.Args, "--web.enable-admin-api")
	tuned.Spec.Template.Spec.Affinity = &corev1.Affinity{}
	if st, f := itemState(t, client(tuned), "Deployment", "kuso-prometheus"); st != StateCurrent {
		t.Fatalf("operator tuning: %s %v", st, f)
	}

	// Still on an older manifest: live and last-applied agree, shipped moved on.
	old := prometheus(t)
	was := old.Spec.Template.Spec.Containers[0].Image
	old.Spec.Template.Spec.Containers[0].Image = "prom/prometheus:v0.0.1"
	old.Annotations[lastApplied] = strings.ReplaceAll(old.Annotations[lastApplied], was, "prom/prometheus:v0.0.1")
	if st, f := itemState(t, client(old), "Deployment", "kuso-prometheus"); st != StateOutdated || len(f) != 1 {
		t.Fatalf("older manifest: %s %v", st, f)
	}

	// Moved by hand away from both.
	edited := old.DeepCopy()
	edited.Spec.Template.Spec.Containers[0].Image = "mirror.example/prometheus:v9"
	if st, f := itemState(t, client(edited), "Deployment", "kuso-prometheus"); st != StateEdited {
		t.Fatalf("hand edit over a changed field: %s %v", st, f)
	}
	if st, _ := itemState(t, client(), "Deployment", "kuso-prometheus"); st != "" {
		t.Fatalf("not installed: %s, want no item", st)
	}
}

// install.sh applies the activator with one replica on a single node; the
// manifest says two. That is the install's choice, not an old manifest.
func TestCheck_ReplicasArePerInstall(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../deploy/kuso-activator.yaml")
	if err != nil {
		t.Fatal(err)
	}
	single := strings.Replace(string(raw), "\n  replicas: 2\n", "\n  replicas: 1\n", 1)
	if single == string(raw) {
		t.Fatal("deploy/kuso-activator.yaml no longer says replicas: 2; install.sh's sed would miss it too")
	}
	var d appsv1.Deployment
	decode(t, []byte(single), "Deployment", "kuso-activator", &d)
	if st, f := itemState(t, client(&d), "Deployment", "kuso-activator"); st != StateCurrent {
		t.Fatalf("single-node install: %s %v", st, f)
	}
}

// install.sh sizes the build cache and metrics caps from the node's free
// disk (r9h L-5). A small disk's sizes are the install's choice, not an old
// manifest.
func TestCheck_DiskSizesArePerInstall(t *testing.T) {
	for _, c := range []struct{ file, kind, name, from, to string }{
		{"prometheus.yaml", "Deployment", "kuso-prometheus", "retention.size=2GB\n", "retention.size=682MB\n"},
		{"buildkitd.yaml", "ConfigMap", "kuso-buildkitd-config", `maxUsedSpace = "16GB"`, `maxUsedSpace = "5GB"`},
	} {
		raw, err := os.ReadFile("../../../deploy/" + c.file)
		if err != nil {
			t.Fatal(err)
		}
		small := strings.Replace(string(raw), c.from, c.to, 1)
		if small == string(raw) {
			t.Fatalf("deploy/%s no longer holds %q; install.sh's sed would miss it too", c.file, c.from)
		}
		var obj metav1.Object
		if c.kind == "Deployment" {
			obj = &appsv1.Deployment{}
		} else {
			obj = &corev1.ConfigMap{}
		}
		decode(t, []byte(small), c.kind, c.name, obj)
		if st, f := itemState(t, client(obj), c.kind, c.name); st != StateCurrent {
			t.Errorf("%s sized for a small disk: %s %v", c.name, st, f)
		}
	}
}

// v0.49.0 replaced the buildkitd Deployment with a DaemonSet that the
// updater never applied.
func TestCheck_DaemonSetReadsPods(t *testing.T) {
	t.Parallel()
	yes := true
	pod := func(ownerKind string) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "kuso",
			Labels:          map[string]string{"app.kubernetes.io/name": "kuso-buildkitd"},
			OwnerReferences: []metav1.OwnerReference{{Kind: ownerKind, Name: "x", Controller: &yes}}}}
	}
	if st, f := itemState(t, client(pod("ReplicaSet")), "DaemonSet", "kuso-buildkitd"); st != StateOutdated {
		t.Errorf("old Deployment's pod: %s %v", st, f)
	}
	raw, err := os.ReadFile("../../../deploy/buildkitd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var ds appsv1.DaemonSet
	decode(t, raw, "DaemonSet", "kuso-buildkitd", &ds)
	current := pod("DaemonSet")
	current.Spec = *ds.Spec.Template.Spec.DeepCopy()
	current.Spec.NodeName = "n1"
	current.Spec.Affinity = &corev1.Affinity{}
	current.Spec.Volumes = append(current.Spec.Volumes, corev1.Volume{Name: "kube-api-access-x"})
	if st, f := itemState(t, client(current), "DaemonSet", "kuso-buildkitd"); st != StateCurrent {
		t.Errorf("shipped pod: %s %v", st, f)
	}
	stale := current.DeepCopy()
	stale.Spec.Containers[0].Image = "moby/buildkit:v0.1.0"
	if st, f := itemState(t, client(stale), "DaemonSet", "kuso-buildkitd"); st != StateOutdated {
		t.Errorf("old image: %s %v", st, f)
	}

	// Requests are reported (no merge base says whose they are, so as an
	// edit); the memory limit is sized per box by install.sh and is not.
	oldSizing := current.DeepCopy()
	oldSizing.Spec.Containers[0].Resources.Requests = corev1.ResourceList{
		corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("512Mi")}
	oldSizing.Spec.Containers[0].Resources.Limits[corev1.ResourceMemory] = resource.MustParse("2Gi")
	st, f := itemState(t, client(oldSizing), "DaemonSet", "kuso-buildkitd")
	if st != StateEdited || len(f) != 2 || !strings.Contains(f[0], "resources.requests.cpu") || !strings.Contains(f[1], "resources.requests.memory") {
		t.Errorf("pre-v0.50 requests: %s %v", st, f)
	}
	sameQty := current.DeepCopy()
	sameQty.Spec.Containers[0].Resources.Requests[corev1.ResourceCPU] = resource.MustParse("0.05")
	if st, f := itemState(t, client(sameQty), "DaemonSet", "kuso-buildkitd"); st != StateCurrent {
		t.Errorf("0.05 CPU == 50m: %s %v", st, f)
	}
}

func TestCheck_ClusterRoleMissingRules(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../deploy/kuso-activator.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cr rbacv1.ClusterRole
	decode(t, raw, "ClusterRole", "kuso-activator", &cr)
	extra := cr.DeepCopy()
	extra.Rules = append(extra.Rules, rbacv1.PolicyRule{APIGroups: []string{"traefik.io"}, Resources: []string{"x"}, Verbs: []string{"get"}})
	if st, f := itemState(t, client(extra), "ClusterRole", "kuso-activator"); st != StateCurrent {
		t.Errorf("extra live permission: %s %v", st, f)
	}
	short := cr.DeepCopy()
	short.Rules = short.Rules[1:]
	if st, f := itemState(t, client(short), "ClusterRole", "kuso-activator"); st != StateOutdated || len(f) == 0 {
		t.Errorf("missing rule: %s %v", st, f)
	}
}

func TestRunPublishesReport(t *testing.T) {
	ctx := context.Background()
	old := prometheus(t)
	was := old.Spec.Template.Spec.Containers[0].Image
	old.Spec.Template.Spec.Containers[0].Image = "prom/prometheus:v0.0.1"
	old.Annotations[lastApplied] = strings.ReplaceAll(old.Annotations[lastApplied], was, "prom/prometheus:v0.0.1")
	kc := client(old, oldBackup(t))
	for range 2 { // create, then update
		Run(ctx, kc, "kuso", slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	cm, err := kc.Clientset.CoreV1().ConfigMaps("kuso").Get(ctx, ReportConfigMap, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	if err := json.Unmarshal([]byte(cm.Data["report"]), &r); err != nil {
		t.Fatal(err)
	}
	if r.ServerVersion != version.Version() || len(r.Behind) != 1 || !strings.Contains(r.Behind[0], "kuso-prometheus") {
		t.Errorf("report = %+v", r)
	}
	if strings.Contains(getBackup(t, kc).Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Args[0], "openssl") == false {
		t.Error("Run did not deliver the backup CronJob")
	}
}

// A CPU request is a pod's share when the node is busy. At 25m against
// buildkitd's 200m, proxied wakes queued behind builds (RUN-11), and the
// registry got the same raise for pull storms (SCL-14): keep both at
// least level with buildkitd whenever any of them is retuned.
func TestPlatformRequestsDoNotTrailBuildkitd(t *testing.T) {
	t.Parallel()
	cpu := func(file, kind, name, container string) resource.Quantity {
		t.Helper()
		raw, err := os.ReadFile("../../../deploy/" + file)
		if err != nil {
			t.Fatal(err)
		}
		var spec corev1.PodSpec
		if kind == "DaemonSet" {
			var d appsv1.DaemonSet
			decode(t, raw, kind, name, &d)
			spec = d.Spec.Template.Spec
		} else {
			var d appsv1.Deployment
			decode(t, raw, kind, name, &d)
			spec = d.Spec.Template.Spec
		}
		for _, c := range spec.Containers {
			if c.Name == container {
				return c.Resources.Requests[corev1.ResourceCPU]
			}
		}
		t.Fatalf("%s: no container %s", name, container)
		return resource.Quantity{}
	}
	build := cpu("buildkitd.yaml", "DaemonSet", "kuso-buildkitd", "buildkitd")
	for _, p := range []struct{ file, name, container string }{
		{"kuso-activator.yaml", "kuso-activator", "activator"},
		{"registry.yaml", "kuso-registry", "registry"},
	} {
		if got := cpu(p.file, "Deployment", p.name, p.container); got.Cmp(build) < 0 {
			t.Errorf("%s requests %s CPU, below buildkitd's %s", p.name, got.String(), build.String())
		}
	}
}
