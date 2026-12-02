package releaserun

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// Rehearsals holds a production deploy until the release hook has passed
// on a throwaway copy of production's database (internal/rehearsal).
type Rehearsals interface {
	// Await starts or joins the rehearsal of image for env and blocks until
	// it ends or ctx is done.
	Await(ctx context.Context, env *kube.KusoEnvironment, image *kube.KusoImage) (RehearsalVerdict, error)
}

// RehearsalVerdict is how the rehearsal of one image ended.
type RehearsalVerdict struct {
	Passed bool
	// Message says why it failed, for the build's release-failed message.
	Message  string
	ExitCode int32
	// Output is the hook's output tail; Evidence the longer report.
	Output   string
	Evidence string
}

// NeedsRehearsal reports whether a deploy to env must wait for a passing
// rehearsal: the hook asks for one and env is its service's production.
func NeedsRehearsal(env *kube.KusoEnvironment) bool {
	return env != nil && env.Spec.Release != nil && env.Spec.Release.Rehearse &&
		len(env.Spec.Release.Command) > 0 && env.Spec.Kind != "preview" && kube.IsProductionEnv(env)
}

// rehearse is Run's gate: a zero Result and nil error let the real hook
// run; anything else is returned as Run's answer.
func (r *Runner) rehearse(ctx context.Context, env *kube.KusoEnvironment, image *kube.KusoImage) (*Result, error) {
	if !NeedsRehearsal(env) {
		return nil, nil
	}
	if r.Rehearsals == nil {
		return &Result{Outcome: OutcomeFailed, Message: "this service asks for a rehearsal before production deploys, but rehearsals are not available on this server"}, nil
	}
	v, err := r.Rehearsals.Await(ctx, env, image)
	if err != nil {
		return nil, err
	}
	if v.Passed {
		return nil, nil
	}
	return &Result{Outcome: OutcomeFailed, ExitCode: v.ExitCode, Message: v.Message, LogTail: v.Output, LogTailLong: v.Evidence}, nil
}

// RehearsalRole is the role label of rehearsal Job pods.
const RehearsalRole = "rehearsal"

// SamplerContainerPrefix names the lock-sampler sidecars of a rehearsal pod.
const SamplerContainerPrefix = "locks-"

// lockSamplerScript prints one sample a second of the write-blocking table
// locks and open transactions in its database, as unit-separated rows:
// T,epoch (one per sample) / L,epoch,pid,mode,table,granted / X,epoch,pid,age.
// Only the copy's own database is read, so a copy on a shared server shows
// nothing of its neighbours.
const lockSamplerScript = `trap 'exit 0' TERM INT
sep=$(printf '\037')
q="SELECT 'T', extract(epoch FROM clock_timestamp())::bigint, '', '', '', ''
UNION ALL
SELECT 'L', extract(epoch FROM clock_timestamp())::bigint, l.pid::text, l.mode, n.nspname || '.' || c.relname, l.granted::text
FROM pg_locks l JOIN pg_class c ON c.oid = l.relation JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE l.locktype = 'relation' AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND l.pid <> pg_backend_pid()
  AND l.mode IN ('ShareLock', 'ShareRowExclusiveLock', 'ExclusiveLock', 'AccessExclusiveLock')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_toast%'
UNION ALL
SELECT 'X', extract(epoch FROM clock_timestamp())::bigint, pid::text, extract(epoch FROM clock_timestamp() - xact_start)::bigint::text, '', ''
FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND xact_start IS NOT NULL"
while :; do
  psql "$DATABASE_URL" -XAtq -F "$sep" -c "$q" 2>/dev/null
  sleep 1
done
`

// LockSamplerScript is the sampler sidecar's script, for tests.
func LockSamplerScript() string { return lockSamplerScript }

// RehearsalJob renders the release Job of env for image as a rehearsal.
// env is the caller's rewrite of the real env: its addon credentials point
// at the copies. The pod gets no internet or platform egress whatever env
// says, and one sampler sidecar per copy conn Secret in samplers. labels
// are added to the Job and its pod.
func (r *Runner) RehearsalJob(env *kube.KusoEnvironment, image *kube.KusoImage, name string, samplers []string, labels map[string]string) *batchv1.Job {
	// Only scalar spec fields change, so a shallow copy leaves env alone.
	sealedEnv := *env
	sealed := &sealedEnv
	sealed.Spec.EnvScope = kube.RehearsalScope
	sealed.Spec.PrivateEgress = true
	sealed.Spec.PlatformAPIEgress = false
	timeout := sealed.Spec.Release.TimeoutSeconds
	if timeout <= 0 {
		timeout = 900
	}
	job := r.buildJob(sealed, image, name, int32(timeout))
	job.Labels["kuso.sislelabs.com/role"] = RehearsalRole
	delete(job.Labels, "kuso.sislelabs.com/release-tag")
	pod := &job.Spec.Template
	pod.Labels["kuso.sislelabs.com/role"] = RehearsalRole
	delete(pod.Labels, kube.LabelReleaseEnv)
	for k, v := range labels {
		job.Labels[k] = v
		pod.Labels[k] = v
	}
	grace := int64(5)
	pod.Spec.TerminationGracePeriodSeconds = &grace
	always := corev1.ContainerRestartPolicyAlways
	for i, conn := range samplers {
		pod.Spec.InitContainers = append(pod.Spec.InitContainers, corev1.Container{
			Name:            fmt.Sprintf("%s%d", SamplerContainerPrefix, i),
			Image:           backup.Image(),
			ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
			RestartPolicy:   &always,
			Command:         []string{"sh", "-c", lockSamplerScript},
			Env: []corev1.EnvVar{{Name: "DATABASE_URL", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: conn}, Key: "DATABASE_URL",
			}}}},
			SecurityContext: &corev1.SecurityContext{
				AllowPrivilegeEscalation: ptrBool(false),
				Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			},
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("128Mi")},
			},
		})
	}
	return job
}

// JobEvidence is what a finished rehearsal Job's pod shows.
type JobEvidence struct {
	// Finished: the release container has terminated.
	Finished bool
	ExitCode int32
	Duration time.Duration
	// Output is the release container's log tail.
	Output string
	// Samples are the sampler sidecars' logs.
	Samples []string
}

// Evidence reads the newest pod of jobName: how the release container
// ended and the sampler sidecars' logs. Best-effort on the logs.
func (r *Runner) Evidence(ctx context.Context, ns, jobName string) (JobEvidence, error) {
	var ev JobEvidence
	pods, err := r.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return ev, fmt.Errorf("list rehearsal pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return ev, nil
	}
	pick := pods.Items[0]
	for _, p := range pods.Items[1:] {
		if p.CreationTimestamp.After(pick.CreationTimestamp.Time) {
			pick = p
		}
	}
	for _, cs := range pick.Status.ContainerStatuses {
		if t := cs.State.Terminated; cs.Name == "release" && t != nil {
			ev.Finished = true
			ev.ExitCode = t.ExitCode
			if !t.StartedAt.IsZero() && !t.FinishedAt.IsZero() {
				ev.Duration = t.FinishedAt.Sub(t.StartedAt.Time)
			}
		}
	}
	_, ev.Output = r.logTail(ctx, ns, jobName)
	for _, c := range pick.Spec.InitContainers {
		if !strings.HasPrefix(c.Name, SamplerContainerPrefix) {
			continue
		}
		if s := r.containerLog(ctx, ns, pick.Name, c.Name); s != "" {
			ev.Samples = append(ev.Samples, s)
		}
	}
	return ev, nil
}

// samplerLogBytes bounds one sampler's log read: an hour of samples with a
// few locks each.
const samplerLogBytes = 8 << 20

func (r *Runner) containerLog(ctx context.Context, ns, pod, container string) string {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	limit := int64(samplerLogBytes)
	stream, err := r.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pod, &corev1.PodLogOptions{Container: container, LimitBytes: &limit}).Stream(ctx)
	if err != nil {
		return ""
	}
	defer stream.Close()
	raw, _ := io.ReadAll(io.LimitReader(stream, limit))
	return string(raw)
}
