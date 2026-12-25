package backuphealth

import (
	"context"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/backup"
	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

// VolumeBackupStatus is the verdict on one service volume's backups.
type VolumeBackupStatus struct {
	Volume      string `json:"volume"`
	Service     string `json:"service"`
	Environment string `json:"environment"`
	Project     string `json:"project,omitempty"`
	MountPath   string `json:"mountPath,omitempty"`
	SizeGi      int    `json:"sizeGi,omitempty"`
	// Scheduled, with its settings: what the volume asks for.
	Scheduled     bool   `json:"scheduled"`
	Schedule      string `json:"schedule,omitempty"`
	RetentionDays int    `json:"retentionDays"`
	StopDuring    bool   `json:"stopDuring,omitempty"`
	// Covered: a scheduled backup exists and has succeeded at least once or
	// is still waiting for its first run.
	Covered bool `json:"covered"`
	// Unprotected: there is no backup of this volume yet, whether or not one
	// is scheduled.
	Unprotected    bool   `json:"unprotected"`
	Healthy        bool   `json:"healthy"`
	SecretPresent  bool   `json:"secretPresent"`
	LastSuccessAt  string `json:"lastSuccessAt,omitempty"`
	LastScheduleAt string `json:"lastScheduleAt,omitempty"`
	// Pending: scheduled, but kuso hasn't set the backup up yet.
	Pending bool `json:"pending,omitempty"`
	// Running is an unfinished backup or restore Job on this volume.
	Running string `json:"running,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// Name identifies the volume in alerts.
func (v VolumeBackupStatus) Name() string { return v.Service + "/" + v.Volume }

// ServiceVolumeBackupStatus groups a service's production volumes.
type ServiceVolumeBackupStatus struct {
	Service     string   `json:"service"`
	Project     string   `json:"project,omitempty"`
	Namespace   string   `json:"namespace"`
	Volumes     []string `json:"volumes"`
	VolumeCount int      `json:"volumeCount"`
	// ScheduleConfigured: at least one volume has a schedule.
	ScheduleConfigured bool `json:"scheduleConfigured"`
	// Covered: every volume has a scheduled backup.
	Covered bool `json:"covered"`
	// Healthy is false while any volume has no working backup. Only a
	// scheduled backup that fails is alerted on (FailingVolumes).
	Healthy bool `json:"healthy"`
	// Exempt: an environment clone. Its data is a copy, schedules are never
	// carried into it, and it doesn't count against the rollup.
	Exempt bool                 `json:"exempt,omitempty"`
	Detail string               `json:"detail,omitempty"`
	Items  []VolumeBackupStatus `json:"items"`
}

// volumeReader caches the reads of one sweep.
type volumeReader struct {
	kc      *kube.Client
	sweep   *sweep
	secrets map[string]bool
}

func newVolumeReader(kc *kube.Client, s *sweep) *volumeReader {
	return &volumeReader{kc: kc, sweep: s, secrets: map[string]bool{}}
}

func (r *volumeReader) load(ctx context.Context, ns, project string) error {
	if _, ok := r.secrets[ns+"/"+project]; ok {
		return nil
	}
	present, err := r.kc.BackupSecretPresent(ctx, ns, project)
	if err != nil {
		return err
	}
	r.secrets[ns+"/"+project] = present
	return nil
}

func (r *volumeReader) judge(ctx context.Context, project string, env *kube.KusoEnvironment, v kube.KusoVolume) (VolumeBackupStatus, error) {
	ns := env.Namespace
	st := VolumeBackupStatus{
		Volume: v.Name, Service: env.Spec.Service, Environment: env.Name, Project: project,
		MountPath: v.MountPath, SizeGi: v.SizeGi, RetentionDays: volbackup.RetentionDays(v.Backup),
		Unprotected: true,
	}
	if err := r.load(ctx, ns, project); err != nil {
		return st, err
	}
	st.SecretPresent = r.secrets[ns+"/"+project]
	jobs, err := r.sweep.volumeJobsIn(ctx, ns)
	if err != nil {
		return st, err
	}
	for i := range jobs {
		j := &jobs[i]
		if j.Labels[volbackup.LabelEnv] == env.Name && j.Labels[volbackup.LabelVolume] == v.Name && !volbackup.Finished(j) {
			st.Running = j.Name
		}
	}
	if b := v.Backup; b != nil && b.Enabled && b.Schedule != "" {
		st.Scheduled, st.Schedule, st.StopDuring = true, b.Schedule, b.StopDuring
	}
	if !st.Scheduled {
		st.Detail = "no backup schedule; if this disk is lost its data is gone"
		return st, nil
	}
	if _, err := cronsched.Normalize(st.Schedule); err != nil {
		st.Covered = true
		st.Detail = "no backup runs, because Kubernetes refuses the schedule: " + err.Error()
		return st, nil
	}
	if !st.SecretPresent {
		st.Detail = "backup storage is not configured in " + ns + ", so every scheduled run fails"
		return st, nil
	}
	st.Covered = true
	cj, err := r.sweep.cronJob(ctx, ns, volbackup.CronJobName(env.Name, v.Name))
	if err != nil {
		return st, err
	}
	if cj == nil {
		bound, err := r.sweep.volumeBound(ctx, ns, volbackup.PVCName(env.Name, v.Name))
		if err != nil {
			return st, err
		}
		if !bound {
			// Nothing has ever mounted it, so there is no data yet.
			st.Covered, st.Healthy = false, true
			st.Detail = "the disk does not exist yet; backups start once the service has run"
			return st, nil
		}
		st.Pending = true
		st.Detail = "the scheduled backup is not set up yet"
		return st, nil
	}
	// The key is what makes every stored copy readable.
	if present, err := r.sweep.secretExists(ctx, ns, backup.VolumeKeySecretName(env.Name)); err == nil && !present {
		st.Detail = "the backup key Secret " + backup.VolumeKeySecretName(env.Name) + " is missing, so runs can't start"
		return st, nil
	} else if err != nil {
		return st, err
	}
	if cj.Status.LastScheduleTime != nil {
		st.LastScheduleAt = cj.Status.LastScheduleTime.UTC().Format(time.RFC3339)
	}
	verdict := judgeCronJob(cj, jobs, time.Now())
	if !verdict.lastSuccess.IsZero() {
		st.LastSuccessAt = verdict.lastSuccess.UTC().Format(time.RFC3339)
	}
	st.Unprotected = !verdict.everSucceeded
	st.Healthy = verdict.problem == ""
	st.Detail = verdict.problem
	if st.Healthy && st.Unprotected {
		st.Detail = "pending first backup"
	}
	if st.Healthy && !st.Unprotected {
		pods, err := r.sweep.volumeBackupPods(ctx, ns)
		if err != nil {
			return st, err
		}
		if tornCopies(cj, jobs, pods) {
			st.Healthy = false
			st.Detail = "files changed during each of the last two scheduled backups, so a database file in them may be torn"
			if !st.StopDuring {
				st.Detail += "; turn on stopDuring for a clean copy"
			}
		}
	}
	return st, nil
}

// tornRuns is how many of the newest scheduled copies in a row must have
// seen files change before the volume is flagged: one busy moment is not a
// pattern.
const tornRuns = 2

func tornCopies(cj *batchv1.CronJob, jobs []batchv1.Job, pods []*corev1.Pod) bool {
	var done []*batchv1.Job
	for i := range jobs {
		j := &jobs[i]
		if ownedBy(j, cj) && !isManualRun(j) && j.Status.Succeeded > 0 && j.Status.CompletionTime != nil {
			done = append(done, j)
		}
	}
	if len(done) < tornRuns {
		return false
	}
	sort.Slice(done, func(a, b int) bool { return done[a].Status.CompletionTime.After(done[b].Status.CompletionTime.Time) })
	for _, j := range done[:tornRuns] {
		if runConsistency(j, pods) != "changed" {
			return false
		}
	}
	return true
}

// runConsistency is the consistency volume-backup.sh wrote to the
// termination message of the Job's successful pod, "" when unknown.
func runConsistency(j *batchv1.Job, pods []*corev1.Pod) string {
	for _, p := range pods {
		if p.Status.Phase != corev1.PodSucceeded || !metav1.IsControlledBy(p, j) {
			continue
		}
		for _, c := range p.Status.ContainerStatuses {
			if t := c.State.Terminated; t != nil && t.ExitCode == 0 {
				for _, line := range strings.Split(t.Message, "\n") {
					if v, ok := strings.CutPrefix(line, "consistency="); ok {
						return strings.TrimSpace(v)
					}
				}
			}
		}
	}
	return ""
}

// EnvVolumes judges the volumes of one env. complete=false when a read
// failed, so the rows can't be trusted.
func EnvVolumes(ctx context.Context, kc *kube.Client, project string, env *kube.KusoEnvironment) (rows []VolumeBackupStatus, complete bool) {
	r := newVolumeReader(kc, newSweepIn(kc, env.Namespace))
	rows = []VolumeBackupStatus{}
	for _, v := range env.Spec.Volumes {
		st, err := r.judge(ctx, project, env, v)
		if err != nil {
			return rows, false
		}
		rows = append(rows, st)
	}
	return rows, true
}

// ComputeServiceVolumes lists every service that declares volumes, across the
// home and project namespaces. A volume with no working backup is unhealthy:
// a disk nobody backs up must not read like one that is.
//
// complete=false when a read failed: rows may be missing.
func ComputeServiceVolumes(ctx context.Context, kc *kube.Client, namespace string) ([]ServiceVolumeBackupStatus, bool) {
	if kc == nil || kc.Dynamic == nil {
		return nil, true
	}
	complete := true
	namespaces, seen := []string{namespace}, map[string]bool{namespace: true}
	projects, err := kc.ListKusoProjects(ctx, namespace)
	if err != nil {
		complete = false
	}
	for i := range projects {
		if ns := projects[i].Spec.Namespace; ns != "" && !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	reader := newVolumeReader(kc, newSweep(kc))
	var out []ServiceVolumeBackupStatus
	for _, ns := range namespaces {
		services, err := kc.ListKusoServices(ctx, ns)
		if err != nil {
			complete = false
			continue
		}
		for i := range services {
			s := &services[i]
			if len(s.Spec.Volumes) == 0 || s.DeletionTimestamp != nil {
				continue
			}
			row, ok := serviceVolumes(ctx, reader, s)
			if !ok {
				complete = false
				continue
			}
			out = append(out, row)
		}
	}
	return out, complete
}

func serviceVolumes(ctx context.Context, r *volumeReader, s *kube.KusoService) (ServiceVolumeBackupStatus, bool) {
	project := s.Spec.Project
	if project == "" {
		project = s.Labels[kube.LabelProject]
	}
	row := ServiceVolumeBackupStatus{Service: s.Name, Project: project, Namespace: s.Namespace, VolumeCount: len(s.Spec.Volumes), Volumes: []string{}, Items: []VolumeBackupStatus{}}
	env := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: s.Name + "-production", Namespace: s.Namespace}}
	env.Spec.Service = s.Name
	for _, v := range s.Spec.Volumes {
		row.Volumes = append(row.Volumes, v.Name)
	}
	if g := s.Labels[kube.LabelEnv]; g != "" && g != "production" {
		row.Exempt = true
		row.Detail = "environment " + g + ": schedules are for production only, so these volumes have no scheduled backup"
		return row, true
	}
	row.Covered, row.Healthy = true, true
	var bad []string
	for _, v := range s.Spec.Volumes {
		if r.kc.Clientset == nil {
			return row, false
		}
		st, err := r.judge(ctx, project, env, v)
		if err != nil {
			return row, false
		}
		row.Items = append(row.Items, st)
		row.ScheduleConfigured = row.ScheduleConfigured || st.Scheduled
		row.Covered = row.Covered && st.Covered
		row.Healthy = row.Healthy && st.Healthy
		if !st.Healthy {
			bad = append(bad, v.Name+": "+st.Detail)
		}
	}
	row.Detail = strings.Join(bad, "; ")
	return row, true
}

// ServiceVolumesHealthy is true when every production volume has a working
// backup.
func ServiceVolumesHealthy(vols []ServiceVolumeBackupStatus) bool {
	for i := range vols {
		if !vols[i].Exempt && !vols[i].Healthy {
			return false
		}
	}
	return true
}

// FailingVolumes are the scheduled backups that don't work. A volume nobody
// scheduled is shown as unprotected but not alerted on, like an addon.
func FailingVolumes(vols []ServiceVolumeBackupStatus) []VolumeBackupStatus {
	var out []VolumeBackupStatus
	for _, s := range vols {
		for _, v := range s.Items {
			if v.Scheduled && !v.Healthy {
				out = append(out, v)
			}
		}
	}
	return out
}

// settleVolumes drops a volume whose backup was not set up on this tick alone:
// turning one on takes kuso up to a minute.
func (w *Watcher) settleVolumes(failing []VolumeBackupStatus) []VolumeBackupStatus {
	pending := map[string]int{}
	var out []VolumeBackupStatus
	for _, v := range failing {
		if v.Pending {
			pending[v.Name()] = w.volumePending[v.Name()] + 1
			if pending[v.Name()] < 2 {
				continue
			}
		}
		out = append(out, v)
	}
	w.volumePending = pending
	return out
}
