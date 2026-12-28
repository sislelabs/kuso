// Package volbackup backs up and restores service volumes: the Jobs, the
// scheduled CronJobs, and the pause a Job may need.
//
// The CronJobs are kuso-server's, not the kusoenvironment chart's. They need
// the bucket Secret that applies to the project, the env CR's UID and the
// service's placement, all of which a chart can only look up, and a lookup in
// the env chart re-upgrades every env's release each resync.
package volbackup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/backup"
	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
)

const (
	LabelRole   = "kuso.sislelabs.com/role"
	LabelEnv    = "kuso.sislelabs.com/environment"
	LabelVolume = "kuso.sislelabs.com/volume"
	// LabelHold marks a Job that runs with the service stopped. It is created
	// suspended and resumed by the Reconciler once the pods are gone.
	LabelHold = "kuso.sislelabs.com/volume-hold"
	// LabelKind is backup, manual or restore.
	LabelKind = "kuso.sislelabs.com/volume-job"

	RoleBackup  = "volume-backup"
	RoleRestore = "volume-restore"

	annKey  = "kuso.sislelabs.com/volume-backup-key"
	annInto = "kuso.sislelabs.com/volume-restore-into"
	annSpec = "kuso.sislelabs.com/volume-backup-spec"

	// DefaultRetentionDays matches the addon default.
	DefaultRetentionDays = 14

	// A backup that stops the service is cut off after an hour so the
	// service comes back; one that doesn't may take as long as an addon's.
	stoppedDeadline = int64(3600)
	runDeadline     = int64(6 * 3600)
)

// Target is one volume of one env.
type Target struct {
	Project string
	Env     *kube.KusoEnvironment
	Volume  string
}

// PVC is the claim the kusoenvironment chart renders for the volume.
func (t Target) PVC() string { return PVCName(t.Env.Name, t.Volume) }

func (t Target) prefix() string { return backup.VolumePrefix(t.Project, t.Env.Name, t.Volume) }

// PVCName mirrors kusoenvironment/templates/pvc.yaml.
func PVCName(envCR, volume string) string {
	if len(envCR) > 63 {
		envCR = strings.TrimRight(envCR[:63], "-")
	}
	return envCR + "-" + volume
}

// baseName leaves room for the suffixes in a 52-character CronJob name.
func baseName(envCR, volume string) string {
	sum := sha256.Sum256([]byte(envCR + "/" + volume))
	if len(envCR) > 30 {
		envCR = strings.TrimRight(envCR[:30], "-")
	}
	return envCR + "-" + hex.EncodeToString(sum[:])[:10]
}

// CronJobName is the volume's scheduled backup CronJob.
func CronJobName(envCR, volume string) string { return baseName(envCR, volume) + "-vb" }

// Placement is where the Job has to run to reach the volume.
type Placement struct {
	// Deployment is the env's, for its node constraints: the first pod to
	// mount an unbound volume decides where the volume lives.
	NodeSelector map[string]string
	Affinity     *corev1.Affinity
	Tolerations  []corev1.Toleration
	// Node pins the Job to the node whose running pod holds the volume.
	Node string
	// Beside prefers the node of this env's pods (CronJobs, where the node
	// isn't known when the spec is written).
	Beside string
}

// PlacementOf copies the node constraints of an env's pod template.
func PlacementOf(tpl *corev1.PodSpec) Placement {
	if tpl == nil {
		return Placement{}
	}
	p := Placement{NodeSelector: tpl.NodeSelector, Tolerations: tpl.Tolerations}
	if tpl.Affinity != nil && tpl.Affinity.NodeAffinity != nil {
		p.Affinity = &corev1.Affinity{NodeAffinity: tpl.Affinity.NodeAffinity.DeepCopy()}
	}
	return p
}

func (p Placement) apply(pod *corev1.PodSpec) {
	pod.NodeSelector = p.NodeSelector
	pod.Tolerations = p.Tolerations
	pod.Affinity = p.Affinity.DeepCopy()
	if p.Node != "" {
		// The volume is attached there; nothing else matters.
		pod.NodeSelector = nil
		pod.Affinity = &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchFields: []corev1.NodeSelectorRequirement{{Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{p.Node}}},
			}}},
		}}
		return
	}
	if p.Beside != "" {
		if pod.Affinity == nil {
			pod.Affinity = &corev1.Affinity{}
		}
		// Preferred: a sleeping or stopped service has no pod to sit beside.
		pod.Affinity.PodAffinity = &corev1.PodAffinity{PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{
			Weight: 100,
			PodAffinityTerm: corev1.PodAffinityTerm{
				TopologyKey:   "kubernetes.io/hostname",
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kusoenvironment", "app.kubernetes.io/instance": p.Beside}},
			},
		}}}
	}
}

func ptr[T any](v T) *T { return &v }

func secretEnv(name, secret, key string, optional bool) corev1.EnvVar {
	ref := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key}
	if optional {
		ref.Optional = ptr(true)
	}
	return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: ref}}
}

func storageEnv(t Target, s3Secret string) []corev1.EnvVar {
	return []corev1.EnvVar{
		secretEnv("BACKUP_ENCRYPTION_KEY", backup.VolumeKeySecretName(t.Env.Name), backup.KeySecretKey, false),
		secretEnv("BUCKET", s3Secret, "bucket", true),
		secretEnv("S3_ENDPOINT", s3Secret, "endpoint", true),
		secretEnv("AWS_ACCESS_KEY_ID", s3Secret, "accessKeyId", true),
		secretEnv("AWS_SECRET_ACCESS_KEY", s3Secret, "secretAccessKey", true),
		secretEnv("AWS_SESSION_TOKEN", s3Secret, "sessionToken", true),
		secretEnv("AWS_DEFAULT_REGION", s3Secret, "region", true),
	}
}

func container(name, script string, caps []corev1.Capability, readOnly bool, env []corev1.EnvVar) corev1.Container {
	return corev1.Container{
		Name: name, Image: backup.Image(), ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
		Command: []string{"sh", "-c"}, Args: []string{script}, Env: env,
		SecurityContext: &corev1.SecurityContext{
			// Root with one or a few capabilities: the files have whatever
			// owner the app's image gave them.
			RunAsUser:                ptr(int64(0)),
			AllowPrivilegeEscalation: ptr(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}, Add: caps},
		},
		Resources: corev1.ResourceRequirements{Requests: smallRequests()},
		VolumeMounts: []corev1.VolumeMount{
			{Name: "data", MountPath: "/volume", ReadOnly: readOnly},
			{Name: "scratch", MountPath: "/tmp"},
		},
	}
}

// BackupOptions are one backup run's settings.
type BackupOptions struct {
	S3Secret string
	Suffix   string
	// RetentionDays 0 prunes nothing.
	RetentionDays int
	Stop          bool
	Placement     Placement
}

func backupContainer(t Target, o BackupOptions, name string) corev1.Container {
	env := append([]corev1.EnvVar{
		{Name: "PROJECT", Value: t.Project},
		{Name: "ENVIRONMENT", Value: t.Env.Name},
		{Name: "VOLUME", Value: t.Volume},
		{Name: "PREFIX", Value: t.prefix()},
		{Name: "OWNER_PREFIX", Value: backup.VolumeEnvPrefix(t.Project, t.Env.Name)},
		{Name: "OWNER_SINCE", Value: t.Env.CreationTimestamp.UTC().Add(-2 * time.Minute).Format("20060102150405")},
		{Name: "OWNER_UID", Value: string(t.Env.UID)},
		{Name: "SUFFIX", Value: o.Suffix},
		{Name: "STOPPED", Value: strconv.FormatBool(o.Stop)},
		{Name: "RETENTION_DAYS", Value: strconv.Itoa(o.RetentionDays)},
	}, storageEnv(t, o.S3Secret)...)
	return container(name, backup.VolumeBackupScript, backup.VolumeBackupCapabilities, true, env)
}

func podTemplate(t Target, role, pvc string, c corev1.Container, p Placement) corev1.PodTemplateSpec {
	tpl := corev1.PodTemplateSpec{
		// No app labels: the Service must not send traffic here. The project
		// label puts the pod in the project's NetworkPolicies, the egress
		// label lets it reach the bucket.
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
			LabelRole: role, LabelEnv: t.Env.Name, kube.LabelProject: t.Project,
			"kuso.sislelabs.com/network-egress-public": "true",
			// The project gets its own bucket key only once every backup
			// pod says it passes the session token (storageEnv does).
			kube.LabelS3SessionToken: "true",
		}},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: ptr(false),
			EnableServiceLinks:           ptr(false),
			// No fsGroup: the kubelet would chgrp the app's files.
			SecurityContext: &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
			Containers:      []corev1.Container{c},
			Volumes: []corev1.Volume{
				{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc}}},
				{Name: "scratch", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
			},
		},
	}
	p.apply(&tpl.Spec)
	return tpl
}

func jobLabels(t Target, role, kind string, hold bool) map[string]string {
	l := map[string]string{
		"app.kubernetes.io/managed-by": "kuso-server",
		LabelRole:                      role, LabelKind: kind,
		LabelEnv: t.Env.Name, LabelVolume: t.Volume, kube.LabelProject: t.Project,
	}
	if hold {
		l[LabelHold] = "true"
	}
	return l
}

func backupJobSpec(t Target, o BackupOptions) batchv1.JobSpec {
	spec := batchv1.JobSpec{
		BackoffLimit: ptr(int32(3)), ActiveDeadlineSeconds: ptr(runDeadline),
		Template: podTemplate(t, RoleBackup, t.PVC(), backupContainer(t, o, "backup"), o.Placement),
	}
	if o.Stop {
		spec.Suspend, spec.BackoffLimit, spec.ActiveDeadlineSeconds = ptr(true), ptr(int32(1)), ptr(stoppedDeadline)
	}
	return spec
}

// ManualJob is an on-demand backup.
func ManualJob(t Target, o BackupOptions, now time.Time) *batchv1.Job {
	o.Suffix = backup.VolumeSuffixManual
	spec := backupJobSpec(t, o)
	spec.BackoffLimit = ptr(int32(0))
	spec.TTLSecondsAfterFinished = ptr(int32(7 * 24 * 3600))
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-vb-manual-%d", baseName(t.Env.Name, t.Volume), now.Unix()), Namespace: t.Env.Namespace,
			Labels: jobLabels(t, RoleBackup, "manual", o.Stop),
		},
		Spec: spec,
	}
}

// RestoreOptions are one restore's settings.
type RestoreOptions struct {
	S3Secret string
	Key      string
	// Into is the new volume's name, "" to restore in place.
	Into string
	// Snapshot saves the current contents first (in place only).
	Snapshot  bool
	Placement Placement
}

// RestoreJob puts a backup back. In place it runs with the service stopped,
// after a copy of the current contents has been saved; into a new volume it
// touches nothing that is in use.
func RestoreJob(t Target, o RestoreOptions, now time.Time) *batchv1.Job {
	inPlace := o.Into == ""
	pvc := t.PVC()
	if !inPlace {
		pvc = PVCName(t.Env.Name, o.Into)
	}
	env := append([]corev1.EnvVar{{Name: "KEY", Value: o.Key}}, storageEnv(t, o.S3Secret)...)
	tpl := podTemplate(t, RoleRestore, pvc, container("restore", backup.VolumeRestoreScript, backup.VolumeRestoreCapabilities, false, env), o.Placement)
	if inPlace && o.Snapshot {
		tpl.Spec.InitContainers = []corev1.Container{backupContainer(t, BackupOptions{
			S3Secret: o.S3Secret, Suffix: backup.VolumeSuffixPreRestore, Stop: true,
		}, "snapshot")}
	}
	spec := batchv1.JobSpec{
		BackoffLimit: ptr(int32(0)), ActiveDeadlineSeconds: ptr(runDeadline),
		TTLSecondsAfterFinished: ptr(int32(7 * 24 * 3600)), Template: tpl,
	}
	if inPlace {
		spec.Suspend = ptr(true)
	}
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name: fmt.Sprintf("%s-vr-%d", baseName(t.Env.Name, t.Volume), now.Unix()), Namespace: t.Env.Namespace,
			Labels:      jobLabels(t, RoleRestore, "restore", inPlace),
			Annotations: map[string]string{annKey: o.Key, annInto: o.Into},
		},
		Spec: spec,
	}
}

// JobKey is the backup a restore Job restores, JobInto the new volume it
// restores into.
func JobKey(j *batchv1.Job) string  { return j.Annotations[annKey] }
func JobInto(j *batchv1.Job) string { return j.Annotations[annInto] }

// RetentionDays resolves a volume's setting.
func RetentionDays(b *kube.KusoVolumeBackup) int {
	if b == nil || b.RetentionDays == nil {
		return DefaultRetentionDays
	}
	return *b.RetentionDays
}

// CronJob is the volume's scheduled backup.
func CronJob(t Target, b *kube.KusoVolumeBackup, s3Secret string, p Placement) *batchv1.CronJob {
	p.Beside = t.Env.Name
	labels := jobLabels(t, RoleBackup, "scheduled", b.StopDuring)
	// Older versions stored Sunday as 7, which Kubernetes refuses.
	schedule := b.Schedule
	if norm, err := cronsched.Normalize(schedule); err == nil {
		schedule = norm
	}
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{
			Name: CronJobName(t.Env.Name, t.Volume), Namespace: t.Env.Namespace,
			Labels:          labels,
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForEnvironment(t.Env)},
		},
		Spec: batchv1.CronJobSpec{
			Schedule:                   schedule,
			TimeZone:                   ptr("Etc/UTC"),
			ConcurrencyPolicy:          batchv1.ForbidConcurrent,
			StartingDeadlineSeconds:    ptr(int64(3600)),
			SuccessfulJobsHistoryLimit: ptr(int32(3)),
			FailedJobsHistoryLimit:     ptr(int32(5)),
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: backupJobSpec(t, BackupOptions{
					S3Secret: s3Secret, RetentionDays: RetentionDays(b), Stop: b.StopDuring, Placement: p,
				}),
			},
		},
	}
	cj.Annotations = map[string]string{annSpec: specHash(cj)}
	return cj
}
