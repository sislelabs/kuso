package volbackup

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

const testEnv = "alpha-web-production"

func prodEnv(mutate func(*kube.KusoEnvironment)) *kube.KusoEnvironment {
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: testEnv, Namespace: "kuso", UID: "uid-1", CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)), Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "production"}},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production",
			Volumes: []kube.KusoVolume{{Name: "data", MountPath: "/data", Backup: &kube.KusoVolumeBackup{Enabled: true, Schedule: "30 2 * * *"}}}},
	}
	if mutate != nil {
		mutate(e)
	}
	return e
}

func fixture(t *testing.T, envs []*kube.KusoEnvironment, svc *kube.KusoService, typed ...runtime.Object) (*Reconciler, *kubefake.Clientset, *time.Time) {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRServices: "KusoServiceList",
	})
	add := func(gvr schema.GroupVersionResource, kind string, obj any, ns string) {
		raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: raw}
		u.SetGroupVersionKind(schema.GroupVersionKind{Group: gvr.Group, Version: gvr.Version, Kind: kind})
		if err := dyn.Tracker().Create(gvr, u, ns); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range envs {
		add(kube.GVREnvironments, "KusoEnvironment", e, e.Namespace)
	}
	if svc != nil {
		add(kube.GVRServices, "KusoService", svc, svc.Namespace)
	}
	cs := kubefake.NewSimpleClientset(typed...)
	now := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	return &Reconciler{Kube: &kube.Client{Dynamic: dyn, Clientset: cs}, Namespace: "kuso",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), now: func() time.Time { return now }}, cs, &now
}

func boundPVC() *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: testEnv + "-data", Namespace: "kuso"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}
}

func deployment() *appsv1.Deployment {
	one := int32(1)
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: testEnv, Namespace: "kuso"}, Spec: appsv1.DeploymentSpec{Replicas: &one,
		Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{NodeSelector: map[string]string{"kuso.sislelabs.com/pool": "db"}, Tolerations: []corev1.Toleration{{Key: "kuso.sislelabs.com/region"}}}}}}
}

func appPod() *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-1", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": testEnv}},
		Spec: corev1.PodSpec{NodeName: "node-2", Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: testEnv + "-data"}}}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func cronJobs(t *testing.T, cs *kubefake.Clientset) []batchv1.CronJob {
	t.Helper()
	l, err := cs.BatchV1().CronJobs(metav1.NamespaceAll).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return l.Items
}

// The scheduled CronJob reads the volume read-only from where the disk is,
// carries the project's network labels, and can't receive the app's traffic.
func TestSyncCronJobs_Shape(t *testing.T) {
	t.Parallel()
	r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)}, nil, boundPVC(), deployment())
	r.tick(context.Background(), true)
	list := cronJobs(t, cs)
	if len(list) != 1 {
		t.Fatalf("cronjobs = %d", len(list))
	}
	cj := list[0]
	if len(cj.Name) > 52 || cj.Name != CronJobName(testEnv, "data") || cj.Spec.Schedule != "30 2 * * *" {
		t.Errorf("name %q schedule %q", cj.Name, cj.Spec.Schedule)
	}
	if len(cj.OwnerReferences) != 1 || cj.OwnerReferences[0].UID != "uid-1" {
		t.Errorf("owner = %+v", cj.OwnerReferences)
	}
	job := cj.Spec.JobTemplate.Spec
	if job.Suspend != nil || cj.Spec.JobTemplate.Labels[LabelHold] != "" {
		t.Error("a plain backup must not stop the service")
	}
	pod := job.Template
	for k := range pod.Labels {
		if strings.HasPrefix(k, "app.kubernetes.io/") || k == kube.LabelService {
			t.Errorf("pod label %s would put it behind the service", k)
		}
	}
	if pod.Labels[kube.LabelProject] != "alpha" || pod.Labels["kuso.sislelabs.com/network-egress-public"] != "true" {
		t.Errorf("pod labels = %v", pod.Labels)
	}
	if pod.Spec.SecurityContext.FSGroup != nil {
		t.Error("an fsGroup would chgrp the app's files")
	}
	c := pod.Spec.Containers[0]
	if !c.VolumeMounts[0].ReadOnly || pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName != testEnv+"-data" {
		t.Errorf("mount = %+v", c.VolumeMounts[0])
	}
	if got := c.SecurityContext.Capabilities.Add; len(got) != 1 || got[0] != "DAC_OVERRIDE" {
		t.Errorf("capabilities = %v", got)
	}
	if pod.Spec.NodeSelector["kuso.sislelabs.com/pool"] != "db" || len(pod.Spec.Tolerations) != 1 || pod.Spec.Affinity.PodAffinity == nil || len(pod.Spec.Affinity.PodAffinity.RequiredDuringSchedulingIgnoredDuringExecution) != 0 {
		t.Errorf("placement = %+v %+v %+v", pod.Spec.NodeSelector, pod.Spec.Tolerations, pod.Spec.Affinity)
	}
	env := map[string]corev1.EnvVar{}
	for _, e := range c.Env {
		env[e.Name] = e
	}
	for k, want := range map[string]string{
		"PREFIX": "alpha/.volumes/" + testEnv + "/data/", "OWNER_UID": "uid-1", "OWNER_SINCE": "20260102030205",
		"RETENTION_DAYS": "14", "STOPPED": "false", "SUFFIX": "",
	} {
		if env[k].Value != want {
			t.Errorf("%s = %q, want %q", k, env[k].Value, want)
		}
	}
	if ref := env["BACKUP_ENCRYPTION_KEY"].ValueFrom.SecretKeyRef; ref.Optional != nil || ref.Name != backup.VolumeKeySecretName(testEnv) {
		t.Errorf("key ref = %+v; a run without its key must not start", ref)
	}
	sec, err := cs.CoreV1().Secrets("kuso").Get(context.Background(), backup.VolumeKeySecretName(testEnv), metav1.GetOptions{})
	if err != nil || len(sec.StringData)+len(sec.Data) == 0 || sec.Labels[backup.KeyRoleLabel] != backup.KeyRoleValue {
		t.Fatalf("key secret: %v %+v", err, sec)
	}

	// The second pass changes nothing, and never a key.
	cs.ClearActions()
	r.tick(context.Background(), true)
	for _, a := range cs.Actions() {
		if v := a.GetVerb(); v != "get" && v != "list" {
			t.Errorf("idle sync wrote: %s %s", v, a.GetResource().Resource)
		}
	}
}

// Previews, clones, disabled volumes, unbound disks and deleted envs get no
// schedule; a schedule nobody asks for any more is removed.
func TestSyncCronJobs_OnlyProductionAndCleanup(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*kube.KusoEnvironment){
		"preview":     func(e *kube.KusoEnvironment) { e.Spec.Kind = "preview"; e.Labels[kube.LabelEnv] = "preview-pr-3" },
		"group clone": func(e *kube.KusoEnvironment) { e.Labels[kube.LabelEnv] = "staging" },
		"custom env":  func(e *kube.KusoEnvironment) { e.Spec.Kind = "custom"; delete(e.Labels, kube.LabelEnv) },
		"disabled":    func(e *kube.KusoEnvironment) { e.Spec.Volumes[0].Backup.Enabled = false },
		"no backup":   func(e *kube.KusoEnvironment) { e.Spec.Volumes[0].Backup = nil },
	} {
		t.Run(name, func(t *testing.T) {
			stale := CronJob(Target{Project: "alpha", Env: prodEnv(nil), Volume: "data"}, &kube.KusoVolumeBackup{Schedule: "0 1 * * *"}, "kuso-backup-s3", Placement{})
			r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(mutate)}, nil, boundPVC(), deployment(), stale)
			r.tick(context.Background(), true)
			if got := cronJobs(t, cs); len(got) != 0 {
				t.Errorf("cronjob left: %v", got[0].Name)
			}
		})
	}
	t.Run("unbound disk", func(t *testing.T) {
		pvc := boundPVC()
		pvc.Status.Phase = corev1.ClaimPending
		r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)}, nil, pvc, deployment())
		r.tick(context.Background(), true)
		if len(cronJobs(t, cs)) != 0 {
			t.Error("a backup pod must not be the first to bind the disk")
		}
	})
	t.Run("changed schedule", func(t *testing.T) {
		r, cs, _ := fixture(t, []*kube.KusoEnvironment{prodEnv(func(e *kube.KusoEnvironment) {
			zero := 0
			e.Spec.Volumes[0].Backup = &kube.KusoVolumeBackup{Enabled: true, Schedule: "0 5 * * *", RetentionDays: &zero, StopDuring: true}
		})}, nil, boundPVC(), deployment(),
			CronJob(Target{Project: "alpha", Env: prodEnv(nil), Volume: "data"}, &kube.KusoVolumeBackup{Schedule: "0 1 * * *"}, "kuso-backup-s3", Placement{}))
		r.tick(context.Background(), true)
		cj := cronJobs(t, cs)[0]
		job := cj.Spec.JobTemplate
		if cj.Spec.Schedule != "0 5 * * *" || job.Labels[LabelHold] != "true" || job.Spec.Suspend == nil || !*job.Spec.Suspend || *job.Spec.ActiveDeadlineSeconds != stoppedDeadline {
			t.Errorf("not updated: %+v", cj.Spec)
		}
	})
}

func getEnv(t *testing.T, r *Reconciler) *kube.KusoEnvironment {
	t.Helper()
	e, err := r.Kube.GetKusoEnvironment(context.Background(), "kuso", testEnv)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func restoreJob(now time.Time) *batchv1.Job {
	return RestoreJob(Target{Project: "alpha", Env: prodEnv(nil), Volume: "data"}, RestoreOptions{S3Secret: "kuso-backup-s3", Key: "k", Snapshot: true}, now)
}

// A Job that needs the service stopped: the env is stopped, the Job waits for
// the pods, runs, and the service comes back; a user's start in between
// doesn't let the app write under it.
func TestHold_Lifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	job := restoreJob(start)
	if job.Spec.Suspend == nil || !*job.Spec.Suspend || len(job.Spec.Template.Spec.InitContainers) != 1 {
		t.Fatalf("an in-place restore must start suspended with a snapshot: %+v", job.Spec)
	}
	r, cs, now := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)},
		&kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}, boundPVC(), deployment(), appPod(), job)
	suspended := func() bool {
		j, err := cs.BatchV1().Jobs("kuso").Get(ctx, job.Name, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return j.Spec.Suspend != nil && *j.Spec.Suspend
	}
	replicas := func() int32 {
		d, _ := cs.AppsV1().Deployments("kuso").Get(ctx, testEnv, metav1.GetOptions{})
		return *d.Spec.Replicas
	}
	r.tick(ctx, false)
	e := getEnv(t, r)
	if !e.Spec.Stopped || e.Annotations[kube.AnnVolumeHold] == "" || replicas() != 0 || !suspended() {
		t.Fatalf("after the first tick: stopped=%v hold=%q replicas=%d suspended=%v", e.Spec.Stopped, e.Annotations[kube.AnnVolumeHold], replicas(), suspended())
	}
	*now = now.Add(time.Minute)
	r.tick(ctx, false)
	if !suspended() {
		t.Fatal("the Job ran while the app's pod was still there")
	}
	_ = cs.CoreV1().Pods("kuso").Delete(ctx, "web-1", metav1.DeleteOptions{})
	r.tick(ctx, false)
	if suspended() {
		t.Fatal("the Job must run once the pods are gone")
	}
	// Someone starts the service, and the operator scales it up.
	if _, err := r.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", testEnv, func(e *kube.KusoEnvironment) error { e.Spec.Stopped = false; return nil }); err != nil {
		t.Fatal(err)
	}
	d, _ := cs.AppsV1().Deployments("kuso").Get(ctx, testEnv, metav1.GetOptions{})
	one := int32(1)
	d.Spec.Replicas = &one
	_, _ = cs.AppsV1().Deployments("kuso").Update(ctx, d, metav1.UpdateOptions{})
	r.tick(ctx, false)
	if !getEnv(t, r).Spec.Stopped || replicas() != 0 {
		t.Fatal("the service must stay down while the Job runs")
	}
	j, _ := cs.BatchV1().Jobs("kuso").Get(ctx, job.Name, metav1.GetOptions{})
	j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}
	_, _ = cs.BatchV1().Jobs("kuso").UpdateStatus(ctx, j, metav1.UpdateOptions{})
	r.tick(ctx, false)
	e = getEnv(t, r)
	if e.Spec.Stopped || e.Annotations[kube.AnnVolumeHold] != "" {
		t.Fatalf("a failed Job must still give the service back: %+v", e.Annotations)
	}
}

// Whoever stopped the service keeps it stopped.
func TestHold_StoppedServiceStaysStopped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	svc := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Namespace: "kuso"}}
	svc.Spec.Stopped = true
	job := restoreJob(time.Now())
	r, cs, now := fixture(t, []*kube.KusoEnvironment{prodEnv(func(e *kube.KusoEnvironment) { e.Spec.Stopped = true })}, svc, boundPVC(), job)
	r.tick(ctx, false)
	*now = now.Add(time.Minute)
	r.tick(ctx, false)
	_ = cs.BatchV1().Jobs("kuso").Delete(ctx, job.Name, metav1.DeleteOptions{})
	r.tick(ctx, false)
	if e := getEnv(t, r); !e.Spec.Stopped || e.Annotations[kube.AnnVolumeHold] != "" {
		t.Errorf("stopped=%v hold=%q", e.Spec.Stopped, e.Annotations[kube.AnnVolumeHold])
	}
}

// Pods that never go: the Job is dropped without running and the service
// comes back. A second Job queued behind it keeps the service down instead.
func TestHold_GiveUpAndQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 11, 30, 2, 30, 0, 0, time.UTC)
	first := restoreJob(start)
	second := restoreJob(start.Add(time.Second))
	second.CreationTimestamp = metav1.NewTime(start.Add(time.Second))
	r, cs, now := fixture(t, []*kube.KusoEnvironment{prodEnv(nil)}, nil, boundPVC(), deployment(), appPod(), first, second)
	r.tick(ctx, false)
	*now = now.Add(giveUp + time.Second)
	r.tick(ctx, false)
	if _, err := cs.BatchV1().Jobs("kuso").Get(ctx, first.Name, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("first job should be dropped: %v", err)
	}
	r.tick(ctx, false)
	if e := getEnv(t, r); !e.Spec.Stopped || !strings.Contains(e.Annotations[kube.AnnVolumeHold], second.Name) {
		t.Fatalf("hold should pass to %s: %v", second.Name, e.Annotations)
	}
	*now = now.Add(giveUp + time.Second)
	r.tick(ctx, false)
	r.tick(ctx, false)
	if e := getEnv(t, r); e.Spec.Stopped || e.Annotations[kube.AnnVolumeHold] != "" {
		t.Errorf("service not given back: %+v", e.Annotations)
	}
}

func TestJobs_PlacementAndNames(t *testing.T) {
	t.Parallel()
	long := prodEnv(func(e *kube.KusoEnvironment) {
		e.Name = "a-very-long-project-name-with-a-long-service-name-production"
	})
	tgt := Target{Project: "alpha", Env: long, Volume: "some-rather-long-volume-name"}
	now := time.Now()
	manual := ManualJob(tgt, BackupOptions{S3Secret: "s", Placement: Placement{Node: "node-2", NodeSelector: map[string]string{"x": "y"}}}, now)
	if len(manual.Name) > 63 || len(RestoreJob(tgt, RestoreOptions{}, now).Name) > 63 || len(CronJobName(long.Name, tgt.Volume)) > 52 {
		t.Errorf("names too long: %s", manual.Name)
	}
	pod := manual.Spec.Template.Spec
	if pod.NodeSelector != nil || pod.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0].Values[0] != "node-2" {
		t.Errorf("a backup of a running service must follow its pod: %+v", pod.Affinity)
	}
	into := RestoreJob(tgt, RestoreOptions{Into: "restored", Key: "k"}, now)
	if into.Spec.Suspend != nil || into.Labels[LabelHold] != "" || len(into.Spec.Template.Spec.InitContainers) != 0 {
		t.Error("a restore into a new volume must not stop the service")
	}
	if got := into.Spec.Template.Spec.Volumes[0].PersistentVolumeClaim.ClaimName; got != PVCName(long.Name, "restored") {
		t.Errorf("claim = %s", got)
	}
	if CronJobName("a", "b-c") == CronJobName("a-b", "c") {
		t.Error("names of different volumes collide")
	}
}

// A scheduled volume backup must not keep its project on the bucket-wide key.
func TestCronJob_LetsTheProjectHaveItsOwnKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cj := CronJob(Target{Project: "alpha", Env: prodEnv(nil), Volume: "data"}, &kube.KusoVolumeBackup{Schedule: "0 1 * * *"}, kube.BackupSecretName, Placement{})
	kc := &kube.Client{Clientset: kubefake.NewSimpleClientset(cj)}
	ready, err := kc.BackupReadersTakeSessionToken(ctx, cj.Namespace, "alpha")
	if err != nil || !ready {
		t.Fatalf("ready=%v err=%v, want the volume backup to accept a project key", ready, err)
	}
}
