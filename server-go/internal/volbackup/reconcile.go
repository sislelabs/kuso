package volbackup

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

func smallRequests() corev1.ResourceList {
	return corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("50m"), corev1.ResourceMemory: resource.MustParse("128Mi")}
}

func specHash(cj *batchv1.CronJob) string {
	raw, _ := json.Marshal([]any{cj.Spec, cj.Labels, cj.OwnerReferences})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])[:16]
}

// EnsureKey creates the env's volume backup key when it is missing and never
// touches an existing one: the dumps in the bucket need the key they were
// sealed with.
func EnsureKey(ctx context.Context, kc *kube.Client, t Target) error {
	name, ns := backup.VolumeKeySecretName(t.Env.Name), t.Env.Namespace
	secrets := kc.Clientset.CoreV1().Secrets(ns)
	if _, err := secrets.Get(ctx, name, metav1.GetOptions{}); err == nil {
		return nil
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("read %s/%s: %w", ns, name, err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return fmt.Errorf("generate volume backup key: %w", err)
	}
	_, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: KeyLabels(t.Project, t.Env.Name)},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{backup.KeySecretKey: []byte(hex.EncodeToString(raw))},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create %s/%s: %w", ns, name, err)
	}
	return nil
}

// KeyLabels mark a volume key Secret. The role is what export, import,
// health, the cluster state archive and project delete find keys by.
func KeyLabels(project, envCR string) map[string]string {
	return map[string]string{
		backup.KeyRoleLabel:            backup.KeyRoleValue,
		"app.kubernetes.io/managed-by": "kuso-server",
		kube.LabelProject:              project,
		LabelEnv:                       envCR,
	}
}

// S3Secret names the bucket Secret a Job in ns reads: the project's own key
// when it has one there, else the shared one.
func S3Secret(ctx context.Context, kc *kube.Client, ns, project string) (string, error) {
	scoped, err := kc.ProjectBackupSecretIn(ctx, ns, project)
	if err != nil {
		return "", err
	}
	if scoped != "" {
		return scoped, nil
	}
	return kube.BackupSecretName, nil
}

// LivePlacement is the env Deployment's node constraints plus, when a pod
// holds the volume right now, that pod's node.
func LivePlacement(ctx context.Context, kc *kube.Client, t Target, pin bool) (Placement, error) {
	var p Placement
	dep, err := kc.Clientset.AppsV1().Deployments(t.Env.Namespace).Get(ctx, t.Env.Name, metav1.GetOptions{})
	switch {
	case err == nil:
		p = PlacementOf(&dep.Spec.Template.Spec)
	case !apierrors.IsNotFound(err):
		return p, fmt.Errorf("get deployment %s: %w", t.Env.Name, err)
	}
	if !pin {
		return p, nil
	}
	pods, err := envPods(ctx, kc, t.Env)
	if err != nil {
		return p, err
	}
	for i := range pods {
		if pods[i].Spec.NodeName != "" && mountsPVC(&pods[i], t.PVC()) {
			p.Node = pods[i].Spec.NodeName
			break
		}
	}
	return p, nil
}

// VolumeNode is the node the env's disks were placed on, "" when that isn't
// recorded or the node is gone.
func VolumeNode(ctx context.Context, kc *kube.Client, t Target) (string, error) {
	names := []string{t.PVC()}
	for _, v := range t.Env.Spec.Volumes {
		names = append(names, PVCName(t.Env.Name, v.Name))
	}
	for _, n := range names {
		pvc, err := kc.Clientset.CoreV1().PersistentVolumeClaims(t.Env.Namespace).Get(ctx, n, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("get pvc %s: %w", n, err)
		}
		node := pvc.Annotations["volume.kubernetes.io/selected-node"]
		if node == "" {
			continue
		}
		if _, err := kc.Clientset.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			continue
		} else if err != nil {
			return "", fmt.Errorf("get node %s: %w", node, err)
		}
		return node, nil
	}
	return "", nil
}

// envPods are the env's own pods that still run.
func envPods(ctx context.Context, kc *kube.Client, env *kube.KusoEnvironment) ([]corev1.Pod, error) {
	list, err := kc.Clientset.CoreV1().Pods(env.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + env.Name})
	if err != nil {
		return nil, fmt.Errorf("list pods of %s: %w", env.Name, err)
	}
	out := list.Items[:0]
	for _, p := range list.Items {
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			out = append(out, p)
		}
	}
	return out, nil
}

func mountsPVC(p *corev1.Pod, pvc string) bool {
	for _, v := range p.Spec.Volumes {
		if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == pvc {
			return true
		}
	}
	return false
}

// Finished reports whether a Job reached a terminal condition.
func Finished(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return j.Status.CompletionTime != nil
}

// hold is the pause recorded on an env CR.
type hold struct {
	Job string    `json:"job"`
	At  time.Time `json:"at"`
	// Stopped: the env was already stopped, so it stays that way.
	Stopped bool `json:"stopped,omitempty"`
}

func readHold(e *kube.KusoEnvironment) *hold {
	raw := e.Annotations[kube.AnnVolumeHold]
	if raw == "" {
		return nil
	}
	var h hold
	if err := json.Unmarshal([]byte(raw), &h); err != nil {
		return &hold{}
	}
	return &h
}

func writeHold(e *kube.KusoEnvironment, h hold) {
	raw, _ := json.Marshal(h)
	if e.Annotations == nil {
		e.Annotations = map[string]string{}
	}
	e.Annotations[kube.AnnVolumeHold] = string(raw)
}

const (
	DefaultInterval = 15 * time.Second
	// MaxTick is the longest a healthy loop can go between beats.
	MaxTick     = DefaultInterval + tickTimeout
	tickTimeout = 45 * time.Second
	// settle lets the operator render the stop before the Job starts: an
	// upgrade already in flight could still scale the pods back up.
	settle = 10 * time.Second
	// giveUp bounds how long a service stays stopped for pods that don't go.
	giveUp = 10 * time.Minute
	// syncEvery is how many ticks pass between CronJob syncs.
	syncEvery = 4
)

// Reconciler keeps the scheduled CronJobs in step with the env CRs and runs
// the pauses. It runs on the leader and keeps no state of its own: a new
// leader picks up where the annotations say.
type Reconciler struct {
	Kube      *kube.Client
	Namespace string
	Notify    *notify.Dispatcher
	Logger    *slog.Logger
	Interval  time.Duration
	// Beat is called after each tick (the liveness heartbeat).
	Beat func()

	now func() time.Time
}

func (r *Reconciler) Run(ctx context.Context) {
	if r.Interval <= 0 {
		r.Interval = DefaultInterval
	}
	t := time.NewTicker(r.Interval)
	defer t.Stop()
	for n := 0; ; n++ {
		r.tick(ctx, n%syncEvery == 0)
		if r.Beat != nil {
			r.Beat()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Reconciler) tick(ctx context.Context, sync bool) {
	ctx, cancel := context.WithTimeout(ctx, tickTimeout)
	defer cancel()
	envs, complete := r.envs(ctx)
	if err := r.reconcileHolds(ctx, envs, complete); err != nil {
		r.Logger.Warn("volume backup: pauses", "err", err)
	}
	if sync {
		if err := r.syncCronJobs(ctx, envs, complete); err != nil {
			r.Logger.Warn("volume backup: sync schedules", "err", err)
		}
	}
}

// envs lists every env CR; false when a list failed, so nothing may be
// deleted or released on the strength of an env being absent.
func (r *Reconciler) envs(ctx context.Context) (map[string]*kube.KusoEnvironment, bool) {
	namespaces, complete := []string{r.Namespace}, true
	projects, err := r.Kube.ListKusoProjects(ctx, r.Namespace)
	if err != nil {
		complete = false
	}
	seen := map[string]bool{r.Namespace: true}
	for i := range projects {
		if ns := projects[i].Spec.Namespace; ns != "" && !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	out := map[string]*kube.KusoEnvironment{}
	for _, ns := range namespaces {
		list, err := r.Kube.ListKusoEnvironments(ctx, ns)
		if err != nil {
			complete = false
			continue
		}
		for i := range list {
			out[ns+"/"+list[i].Name] = &list[i]
		}
	}
	return out, complete
}

// syncCronJobs writes one CronJob per scheduled volume and removes the ones
// nothing asks for any more.
func (r *Reconciler) syncCronJobs(ctx context.Context, envs map[string]*kube.KusoEnvironment, complete bool) error {
	list, err := r.Kube.Clientset.BatchV1().CronJobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: LabelRole + "=" + RoleBackup})
	if err != nil {
		return fmt.Errorf("list cronjobs: %w", err)
	}
	have := map[string]*batchv1.CronJob{}
	for i := range list.Items {
		have[list.Items[i].Namespace+"/"+list.Items[i].Name] = &list.Items[i]
	}
	want := map[string]bool{}
	var errs []error
	for _, e := range envs {
		if e.DeletionTimestamp != nil || !kube.IsProductionEnv(e) {
			continue
		}
		for _, v := range e.Spec.Volumes {
			if v.Backup == nil || !v.Backup.Enabled || v.Backup.Schedule == "" {
				continue
			}
			t := Target{Project: e.Spec.Project, Env: e, Volume: v.Name}
			id := e.Namespace + "/" + CronJobName(e.Name, v.Name)
			want[id] = true
			if err := r.syncOne(ctx, t, v.Backup, have[id]); err != nil {
				errs = append(errs, fmt.Errorf("%s/%s volume %s: %w", e.Namespace, e.Name, v.Name, err))
			}
		}
	}
	if complete {
		for id, cj := range have {
			if want[id] || cj.Labels["app.kubernetes.io/managed-by"] != "kuso-server" {
				continue
			}
			// Background: a run in flight goes with its CronJob.
			bg := metav1.DeletePropagationBackground
			if err := r.Kube.Clientset.BatchV1().CronJobs(cj.Namespace).Delete(ctx, cj.Name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
				errs = append(errs, fmt.Errorf("delete %s: %w", id, err))
			}
		}
	}
	return errors.Join(errs...)
}

func (r *Reconciler) syncOne(ctx context.Context, t Target, b *kube.KusoVolumeBackup, cur *batchv1.CronJob) error {
	if cur == nil {
		// A claim waiting for its first consumer must not be bound by a
		// backup pod: the app's own pod decides where the disk lives.
		pvc, err := r.Kube.Clientset.CoreV1().PersistentVolumeClaims(t.Env.Namespace).Get(ctx, t.PVC(), metav1.GetOptions{})
		if apierrors.IsNotFound(err) || (err == nil && pvc.Status.Phase != corev1.ClaimBound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("get pvc: %w", err)
		}
	}
	if err := EnsureKey(ctx, r.Kube, t); err != nil {
		return err
	}
	s3, err := S3Secret(ctx, r.Kube, t.Env.Namespace, t.Project)
	if err != nil {
		return err
	}
	p, err := LivePlacement(ctx, r.Kube, t, false)
	if err != nil {
		return err
	}
	want := CronJob(t, b, s3, p)
	api := r.Kube.Clientset.BatchV1().CronJobs(want.Namespace)
	if cur == nil {
		_, err = api.Create(ctx, want, metav1.CreateOptions{})
		return err
	}
	if cur.Annotations[annSpec] == want.Annotations[annSpec] {
		return nil
	}
	next := cur.DeepCopy()
	next.Spec, next.Labels, next.OwnerReferences = want.Spec, want.Labels, want.OwnerReferences
	if next.Annotations == nil {
		next.Annotations = map[string]string{}
	}
	next.Annotations[annSpec] = want.Annotations[annSpec]
	_, err = api.Update(ctx, next, metav1.UpdateOptions{})
	return err
}

// reconcileHolds stops a service for a Job that needs it stopped, resumes
// the Job once its pods are gone, and starts the service again when no such
// Job is left.
func (r *Reconciler) reconcileHolds(ctx context.Context, envs map[string]*kube.KusoEnvironment, complete bool) error {
	list, err := r.Kube.Clientset.BatchV1().Jobs(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: LabelHold + "=true"})
	if err != nil {
		return fmt.Errorf("list jobs: %w", err)
	}
	active := map[string][]*batchv1.Job{}
	for i := range list.Items {
		j := &list.Items[i]
		if Finished(j) || j.DeletionTimestamp != nil {
			continue
		}
		id := j.Namespace + "/" + j.Labels[LabelEnv]
		active[id] = append(active[id], j)
	}
	var errs []error
	for id, jobs := range active {
		sort.Slice(jobs, func(a, b int) bool { return jobs[a].CreationTimestamp.Before(&jobs[b].CreationTimestamp) })
		e := envs[id]
		if e == nil || e.DeletionTimestamp != nil {
			if complete || e != nil {
				for _, j := range jobs {
					errs = append(errs, r.deleteJob(ctx, j))
				}
			}
			continue
		}
		errs = append(errs, r.holdEnv(ctx, e, jobs))
	}
	for id, e := range envs {
		if e.Annotations[kube.AnnVolumeHold] != "" && len(active[id]) == 0 {
			errs = append(errs, r.release(ctx, e))
		}
	}
	return errors.Join(errs...)
}

func (r *Reconciler) deleteJob(ctx context.Context, j *batchv1.Job) error {
	bg := metav1.DeletePropagationBackground
	err := r.Kube.Clientset.BatchV1().Jobs(j.Namespace).Delete(ctx, j.Name, metav1.DeleteOptions{PropagationPolicy: &bg})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

func (r *Reconciler) holdEnv(ctx context.Context, e *kube.KusoEnvironment, jobs []*batchv1.Job) error {
	now := r.clock()
	h := readHold(e)
	var job *batchv1.Job
	if h != nil {
		for _, j := range jobs {
			if j.Name == h.Job {
				job = j
			}
		}
	}
	if job == nil {
		// First Job for this env, or the next one after the last finished.
		// The service stays down between them.
		job = jobs[0]
		if _, err := r.Kube.UpdateKusoEnvironmentWithRetry(ctx, e.Namespace, e.Name, func(c *kube.KusoEnvironment) error {
			next := hold{Job: job.Name, At: now, Stopped: c.Spec.Stopped}
			if prev := readHold(c); prev != nil {
				next.Stopped = prev.Stopped
			}
			writeHold(c, next)
			c.Spec.Stopped = true
			return nil
		}); err != nil {
			return fmt.Errorf("stop %s: %w", e.Name, err)
		}
		r.Logger.Info("volume backup: service stopped", "env", e.Name, "job", job.Name)
		return r.scaleDown(ctx, e)
	}
	if !e.Spec.Stopped {
		// Started past the API (kubectl). The Job may be replacing its files;
		// one that hasn't begun waits out the operator again.
		h.At = now
		if _, err := r.Kube.UpdateKusoEnvironmentWithRetry(ctx, e.Namespace, e.Name, func(c *kube.KusoEnvironment) error {
			writeHold(c, *h)
			c.Spec.Stopped = true
			return nil
		}); err != nil {
			return fmt.Errorf("stop %s: %w", e.Name, err)
		}
	}
	if err := r.scaleDown(ctx, e); err != nil {
		return err
	}
	if job.Spec.Suspend == nil || !*job.Spec.Suspend {
		return nil
	}
	pods, err := envPods(ctx, r.Kube, e)
	if err != nil {
		return err
	}
	if len(pods) > 0 {
		if now.Sub(h.At) < giveUp {
			return nil
		}
		r.Logger.Warn("volume backup: pods did not stop, giving up", "env", e.Name, "job", job.Name, "pods", len(pods))
		if r.Notify != nil {
			msg := fmt.Sprintf("%s: its pods did not stop within %s, so %s did not run. Nothing was changed and the service is starting again.", e.Name, giveUp, job.Name)
			r.Notify.Emit(notify.Event{Type: notify.EventBackupFailed, Timestamp: now.UTC(), Title: "✗ Volume job did not run", Description: msg, Body: msg, Severity: "error", Project: e.Spec.Project,
				// As in backupjobs, so the next run of the same kind closes it.
				Extra: map[string]string{"job": job.Name, "kind": map[bool]string{true: "restore", false: "backup"}[job.Labels[LabelRole] == RoleRestore], "addon": "", "environment": job.Labels[LabelEnv], "volume": job.Labels[LabelVolume]}})
		}
		return r.deleteJob(ctx, job)
	}
	if now.Sub(h.At) < settle {
		return nil
	}
	if _, err := r.Kube.Clientset.BatchV1().Jobs(job.Namespace).Patch(ctx, job.Name, types.MergePatchType, []byte(`{"spec":{"suspend":false}}`), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("resume %s: %w", job.Name, err)
	}
	return nil
}

// scaleDown takes the pods away without waiting for the operator.
func (r *Reconciler) scaleDown(ctx context.Context, e *kube.KusoEnvironment) error {
	deps := r.Kube.Clientset.AppsV1().Deployments(e.Namespace)
	dep, err := deps.Get(ctx, e.Name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("get deployment %s: %w", e.Name, err)
	}
	if dep.Spec.Replicas != nil && *dep.Spec.Replicas == 0 {
		return nil
	}
	if _, err := deps.Patch(ctx, e.Name, types.MergePatchType, []byte(`{"spec":{"replicas":0}}`), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("scale down %s: %w", e.Name, err)
	}
	return nil
}

// release gives the env back its service's own stopped setting, which may
// have changed while it was held.
func (r *Reconciler) release(ctx context.Context, e *kube.KusoEnvironment) error {
	h := readHold(e)
	wanted := func() (bool, error) {
		svc, err := r.Kube.GetKusoService(ctx, e.Namespace, e.Spec.Service)
		switch {
		case err == nil:
			return svc.Spec.Stopped, nil
		case apierrors.IsNotFound(err):
			return h != nil && h.Stopped, nil
		}
		return false, fmt.Errorf("get service %s: %w", e.Spec.Service, err)
	}
	stopped, err := wanted()
	if err != nil {
		return err
	}
	// give writes only while the env carries the hold this decided on: one
	// taken since (by a newer leader) is not this one's to drop.
	give := func(holding string) (bool, error) {
		if _, err := r.Kube.UpdateKusoEnvironmentWithRetry(ctx, e.Namespace, e.Name, func(c *kube.KusoEnvironment) error {
			if c.Annotations[kube.AnnVolumeHold] != holding {
				return kube.ErrAbortRetry
			}
			delete(c.Annotations, kube.AnnVolumeHold)
			c.Spec.Stopped = stopped
			return nil
		}); errors.Is(err, kube.ErrAbortRetry) {
			return false, nil
		} else if err != nil {
			return false, fmt.Errorf("start %s: %w", e.Name, err)
		}
		return true, nil
	}
	if gave, err := give(e.Annotations[kube.AnnVolumeHold]); err != nil || !gave {
		if !gave && err == nil {
			r.Logger.Info("volume backup: the env has another hold now; leaving it", "env", e.Name)
		}
		return err
	}
	// A stop or start saved while the hold was on changed nothing on the env.
	if now, err := wanted(); err == nil && now != stopped {
		stopped = now
		if _, err := give(""); err != nil {
			return err
		}
	}
	r.Logger.Info("volume backup: service released", "env", e.Name, "stopped", stopped)
	return nil
}
