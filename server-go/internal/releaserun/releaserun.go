// Package releaserun runs the optional pre-deploy release Job that
// gates image promotion on the build poller. Heroku-style release
// phase: ./bin/migrate runs as a Job against the NEW build's image
// before the env's deployment ever sees the new tag. On Job failure
// the image tag is NOT patched; existing pods keep running the
// previous image.
//
// Why a separate package: the build poller is already 2k lines and
// the Job-template + poll + log-tail concerns are independent enough
// to live on their own. The poller calls Run() from its promote
// path and treats the result as a binary go/no-go.
package releaserun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// Outcome captures the terminal state of a release Job.
type Outcome string

const (
	// OutcomeSucceeded — Job completed with exit code 0. Build poller
	// patches the image tag onto the env.
	OutcomeSucceeded Outcome = "succeeded"
	// OutcomeFailed — Job completed with non-zero exit. Build poller
	// marks the build release-failed and skips the image patch.
	OutcomeFailed Outcome = "failed"
	// OutcomeTimedOut — Job exceeded its activeDeadlineSeconds. Kube
	// auto-terminated it; we treat this the same as Failed for the
	// promote gate but the notify event distinguishes it.
	OutcomeTimedOut Outcome = "timed-out"
)

// Result is what Run() returns. JobName lets callers fetch logs after
// the fact via Logs().
type Result struct {
	Outcome  Outcome
	JobName  string
	ExitCode int32
	Message  string
	// LogTail is the last few non-empty lines of the release pod's log,
	// set on failed/timed-out outcomes when the log is readable. The Job
	// condition Message is k8s boilerplate ("Job has reached the specified
	// backoff limit"); this is where the migration says why it failed.
	LogTail string
	// LogTailLong is the same log with up to logTailLongLines lines, for
	// the build detail view (LogTail stays short for notification cards).
	LogTailLong string
	// Skipped is set alongside OutcomeSucceeded when the hook was
	// deliberately not run; Message says why. See ProductionDataGuard.
	Skipped bool
}

// logTailLines is how many log lines a failed Result carries.
const logTailLines = 10

// logTailLongLines bounds LogTailLong; logTailLongBytes bounds the read.
const (
	logTailLongLines = 200
	logTailLongBytes = 32 << 10
)

// waitForAddonsScript is the wait-for-addons initContainer body. It
// derives host:port from whichever of DATABASE_URL / REDIS_URL / NATS_URL
// are present in the release env and TCP-waits (busybox `nc -z`, all addons
// concurrently) until each accepts a connection, up to ~120s. This rides out the window where a
// freshly-provisioned addon is still bootstrapping, or where an addon
// reconcile briefly re-applies its Service. A var that is unset or has no
// derivable host:port is skipped (not every app uses every datastore, and
// DATABASE_URL may be a file or a hosted service without a port).
// Exits non-zero only if a present addon never comes up within the budget —
// that's a real failure worth surfacing, distinct from a transient blip.
const waitForAddonsScript = `set -u
# default_port <scheme> <port when there is no scheme> -> the port a URL
# without one means, or nothing when that is not known.
default_port() {
  case "${1%%+*}" in
    '')                            printf '%s' "$2" ;;
    postgres|postgresql|postgis)   echo 5432 ;;
    mysql|mysql2|mariadb)          echo 3306 ;;
    mongodb)                       [ "$1" = mongodb ] && echo 27017 ;;
    sqlserver|mssql)               echo 1433 ;;
    redis|rediss|valkey|valkeys)   echo 6379 ;;
    nats|tls)                      echo 4222 ;;
  esac
}

# host_port_from_url <url> <port when there is no scheme> -> prints
# "host port" parsed from a scheme://[user[:pass]]@host[:port]/... connection
# string, or nothing when there is no host and port to wait for (a SQLite
# file, a mongodb+srv:// name).
host_port_from_url() {
  u=$1
  case "$u" in
    *://*) scheme=$(printf '%s' "${u%%://*}" | tr 'A-Z' 'a-z') ;;
    file:*|sqlite:*|*=*|*'('*) return 0 ;; # a file or a driver's own DSN
    *) scheme= ;;
  esac
  # drop the scheme.
  rest=$(printf '%s' "$u" | sed -e 's#^[a-zA-Z][a-zA-Z0-9+.-]*://##')
  # authority is everything before the first / or ? (the path/query).
  authority=$(printf '%s' "$rest" | sed -e 's#[/?].*$##')
  # strip userinfo up to the LAST @ (passwords can contain @, e.g.
  # postgres://user:p@ss@host:5432) so we keep only host[:port].
  case "$authority" in
    *@*) hostport=$(printf '%s' "$authority" | sed -e 's#^.*@##') ;;
    *)   hostport=$authority ;;
  esac
  # Several hosts are comma-separated (nats://a@h1,nats://a@h2): wait for
  # the first. Only now, a password can hold a comma too.
  hostport=${hostport%%,*}
  case "$hostport" in
    \[*\]*) # [IPv6]:port
      host=${hostport#\[}; host=${host%%\]*}
      port=$(printf '%s' "${hostport##*\]}" | sed -n 's#^:\([0-9][0-9]*\).*$#\1#p') ;;
    *)
      host=$(printf '%s' "$hostport" | sed -e 's#:.*$##')
      port=$(printf '%s' "$hostport" | sed -n 's#^[^:]*:\([0-9][0-9]*\).*$#\1#p') ;;
  esac
  [ -z "$port" ] && port=$(default_port "$scheme" "$2")
  { [ -z "$host" ] || [ -z "$port" ]; } && return 0
  printf '%s %s' "$host" "$port"
}

wait_one() {
  name=$1; host=$2; port=$3
  [ -z "$host" ] && return 0
  echo "wait-for-addons: waiting for $name at $host:$port"
  # WAIT_FOR_ADDONS_ATTEMPTS counts the 2s slots of the old fixed retry;
  # callers size their budget with it, so it still means attempts x 2s.
  budget=$(( ${WAIT_FOR_ADDONS_ATTEMPTS:-60} * 2 ))
  deadline=$(( $(date +%s) + budget ))
  while :; do
    # A fresh pod's first SYN is often dropped until its network policy
    # is programmed; a short timeout and a quick retry get through as
    # soon as it is, instead of sitting out a 2s timeout plus a 2s sleep.
    if nc -z -w 1 "$host" "$port" 2>/dev/null; then
      echo "wait-for-addons: $name reachable at $host:$port"
      return 0
    fi
    [ "$(date +%s)" -lt "$deadline" ] || break
    sleep 0.25
  done
  echo "wait-for-addons: $name at $host:$port not reachable after ${budget}s" >&2
  return 1
}

# One background probe per addon: the wait is the slowest addon, not the sum.
pids=""
if [ -n "${DATABASE_URL:-}" ]; then
  set -- $(host_port_from_url "$DATABASE_URL" 5432); wait_one postgres "${1:-}" "${2:-}" & pids="$pids $!"
fi
if [ -n "${REDIS_URL:-}" ]; then
  set -- $(host_port_from_url "$REDIS_URL" 6379); wait_one redis "${1:-}" "${2:-}" & pids="$pids $!"
fi
if [ -n "${NATS_URL:-}" ]; then
  set -- $(host_port_from_url "$NATS_URL" 4222); wait_one nats "${1:-}" "${2:-}" & pids="$pids $!"
fi
rc=0
for pid in $pids; do
  wait "$pid" || rc=1
done
# Strict (default): a present addon that never answers is a failure — the
# release Job runs with backoffLimit 0 and wants a clear verdict, not a
# migration attempted against nothing. Soft (WAIT_FOR_ADDONS_SOFT=1): app
# pods. Some apps hold a DATABASE_URL/REDIS_URL they only touch lazily, or
# one that is plain wrong yet has never stopped them running; turning that
# into a hard block would fail a rollout that used to succeed. Warn loudly
# and hand over to the app, which knows whether it can live without it.
if [ "$rc" -ne 0 ] && [ "${WAIT_FOR_ADDONS_SOFT:-}" = "1" ]; then
  echo "wait-for-addons: not every addon answered — starting the app anyway (WAIT_FOR_ADDONS_SOFT=1)" >&2
  exit 0
fi
exit $rc
`

// waitForAddonsImage gets the app's env. Pinned by hack/release.sh.
const waitForAddonsImage = "busybox:1.38@sha256:850f8d5ddea5167d5818f023fbbf809d9dcffc9d3c844e597e26b27b401ab7d5"

// WaitForAddonsInitContainer returns the init container that TCP-waits on the
// addon endpoints derived from the supplied env (DATABASE_URL / REDIS_URL /
// NATS_URL) before the main container runs. Shared by the release Job (here)
// and the preview post-seed migrate Job (previewdb) so both ride out the
// window where a freshly-provisioned or reconciling addon's ClusterIP
// transiently refuses connections — without it a one-shot migrate Job
// (backoffLimit 0) permanently fails on a transient `connection refused`.
// envVars + envFrom must match the main container's so $DATABASE_URL resolves.
func WaitForAddonsInitContainer(envVars []corev1.EnvVar, envFrom []corev1.EnvFromSource) corev1.Container {
	return corev1.Container{
		Name:    "wait-for-addons",
		Image:   waitForAddonsImage,
		Env:     envVars,
		EnvFrom: envFrom,
		Command: []string{"sh", "-c", waitForAddonsScript},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptrBool(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("10m"),
				corev1.ResourceMemory: resource.MustParse("16Mi"),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("100m"),
				corev1.ResourceMemory: resource.MustParse("64Mi"),
			},
		},
	}
}

// Runner runs release Jobs. Created once per server boot; reused
// across calls. The Kube client + project namespace resolver are
// shared with the rest of the server.
type Runner struct {
	Kube *kube.Client
	// Rehearsals gates production deploys of services that ask for a
	// rehearsal (NeedsRehearsal). Nil fails those deploys closed.
	Rehearsals Rehearsals
}

// New constructs a Runner. Kube is required.
func New(k *kube.Client) *Runner {
	return &Runner{Kube: k}
}

// Run executes the release hook for one env + image. It's synchronous
// — the caller polls inside this call. Idempotency: Job name is
// derived from env + image tag, so two callers (or a retry) for the
// same (env, image) reuse the same Job and observe the same outcome.
//
// Preconditions:
//   - env.Spec.Release.Command must be non-empty (caller's gate).
//   - image.Tag must be non-empty (the build poller fills this in).
//
// On any return Result.JobName is set so the caller can deep-link.
func (r *Runner) Run(ctx context.Context, ns string, env *kube.KusoEnvironment, image *kube.KusoImage) (Result, error) {
	if env == nil || env.Spec.Release == nil || len(env.Spec.Release.Command) == 0 {
		return Result{}, fmt.Errorf("releaserun: env has no release.command")
	}
	if image == nil || image.Tag == "" {
		return Result{}, fmt.Errorf("releaserun: image tag required")
	}
	reason, err := r.ProductionDataGuard(ctx, ns, env)
	if err != nil {
		return Result{}, err
	}
	if reason != "" {
		slog.Warn("release hook skipped: env would migrate production data",
			"project", env.Spec.Project, "env", env.Name, "tag", image.Tag, "reason", reason)
		return Result{Outcome: OutcomeSucceeded, Skipped: true, Message: reason}, nil
	}
	jobName := jobNameFor(env.Name, image)
	timeout := env.Spec.Release.TimeoutSeconds
	if timeout <= 0 {
		timeout = 900
	}

	// Fast-path: a prior run for the same (env, tag) already
	// succeeded. Re-deploys of the same image should not re-run
	// migrations. If the Job exists in any phase, observe it
	// rather than create a new one.
	existing, gerr := r.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, jobName, metav1.GetOptions{})
	if gerr == nil && !jobFailed(existing) {
		return r.poll(ctx, ns, jobName, time.Duration(timeout)*time.Second)
	}
	if gerr == nil {
		// A FAILED Job for this (env, tag) is a previous attempt, not a
		// result to reuse. Manual triggers resolve the real commit SHA, so
		// redeploying the same commit after fixing the env or the data hits
		// this name again — reusing the failure made a failed migration
		// impossible to retry without a new commit. Replace it.
		if err := r.replaceFailedJob(ctx, ns, jobName); err != nil {
			return Result{JobName: jobName}, err
		}
		gerr = apierrors.NewNotFound(batchv1.Resource("jobs"), jobName)
	}
	if !apierrors.IsNotFound(gerr) {
		return Result{JobName: jobName}, fmt.Errorf("get release job: %w", gerr)
	}
	// Before the database is held: a rehearsal can take as long as copying
	// production's data does.
	if res, err := r.rehearse(ctx, env, image); err != nil || res != nil {
		if res == nil {
			return Result{}, err
		}
		return *res, nil
	}

	release, err := r.holdAddons(ctx, ns, env)
	if err != nil {
		return Result{JobName: jobName}, err
	}
	defer release()
	mounted, err := r.Kube.RenewUnsetMounts(ctx, env)
	if err != nil {
		return Result{JobName: jobName}, fmt.Errorf("settle what the release hook mounts: %w", err)
	}
	job := r.buildJob(mounted, image, jobName, int32(timeout))
	if _, err := r.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{}); err != nil {
		if apierrors.IsAlreadyExists(err) {
			// Race: another caller created it between our GET and
			// CREATE. Fall through to polling the one that won.
			_ = existing
		} else {
			return Result{JobName: jobName}, fmt.Errorf("create release job: %w", err)
		}
	}

	release()
	return r.poll(ctx, ns, jobName, time.Duration(timeout)*time.Second)
}

// migrateLockWait covers another service starting its hook on the same database.
var migrateLockWait = 10 * time.Second

// holdAddons keeps the hook from starting on a database that is being
// restored, switched or restarted (addonop.ErrBusy). Released once the Job
// exists: from then on the Job itself is seen.
func (r *Runner) holdAddons(ctx context.Context, ns string, env *kube.KusoEnvironment) (func(), error) {
	var names []string
	for _, sec := range kube.PodSecretNames(kube.CoreEnvVars(env.Spec.EnvVars), env.Spec.EnvFromSecrets) {
		if n, ok := strings.CutSuffix(sec, "-conn"); ok {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	var locks []*addonop.Lock
	release := func() {
		for _, l := range locks {
			l.Release(ctx)
		}
		locks = nil
	}
	guard := addonop.For(r.Kube)
	for _, n := range slices.Compact(names) {
		l, err := guard.BeginWait(ctx, ns, n, addonop.Migrate, addonop.StartTTL, migrateLockWait, 250*time.Millisecond)
		if err != nil {
			release()
			return nil, fmt.Errorf("release hook: %w", err)
		}
		locks = append(locks, l)
	}
	return release, nil
}

// nonMigratedAddonKinds are addon kinds a release hook doesn't migrate, so
// sharing production's copy with a non-production env is not a reason to
// skip the hook. Any other kind (and an unknown one) is treated as a
// database.
var nonMigratedAddonKinds = map[string]bool{
	"s3": true, "mailpit": true, "redis": true, "valkey": true,
	"nats": true, "rabbitmq": true, "redpanda": true, "meilisearch": true,
}

// IsDatabaseKind reports whether an addon kind holds data a migration or
// seed writes.
func IsDatabaseKind(kind string) bool { return !nonMigratedAddonKinds[kind] }

// ProductionDataGuard returns a non-empty reason when a non-production env
// (an env group like staging, or a named env) reaches a PRODUCTION database
// addon through envFromSecrets or a secretKeyRef. An env group with an addon
// policy of "shared" mounts production's conn by design, and its release
// Job inherits those mounts, so running the hook would migrate production
// from staging's image. Production and unlabelled envs are never guarded.
// A failed addon list is returned as an error: the hook must not run
// against a database we couldn't rule out as production's.
func (r *Runner) ProductionDataGuard(ctx context.Context, ns string, env *kube.KusoEnvironment) (string, error) {
	if r.Kube == nil {
		return "", nil
	}
	hits, err := ProductionAddons(ctx, r.Kube, ns, env, false, func(kind string) bool { return !IsDatabaseKind(kind) })
	if err != nil {
		return "", fmt.Errorf("releaserun: list addons for production-data guard: %w", err)
	}
	group := env.Labels[kube.LabelEnv]
	if len(hits) == 0 {
		return "", nil
	}
	return fmt.Sprintf("release hook not run for %s env %q: it uses production addon(s) %s, so the migration would run against production's data; give this env its own copy of the addon to run migrations here", env.Name, group, strings.Join(hits, ", ")), nil
}

// ProductionAddons names the production addons a non-production env reaches
// through envFromSecrets or a secretKeyRef, leaving out kinds ignore
// accepts. A read-only bucket Secret counts only with readOnly: it can't
// damage the data, but it does show it. Production and unlabelled envs
// always yield none.
func ProductionAddons(ctx context.Context, k *kube.Client, ns string, env *kube.KusoEnvironment, readOnly bool, ignore func(kind string) bool) ([]string, error) {
	if g := env.Labels[kube.LabelEnv]; g == "" || g == "production" {
		return nil, nil
	}
	addons, err := k.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: env.Spec.Project})
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}
	prodConn := map[string]string{}
	for _, a := range addons {
		if g := a.Labels[kube.LabelEnv]; g != "" && g != "production" {
			continue
		}
		if ignore != nil && ignore(a.Spec.Kind) {
			continue
		}
		prodConn[a.Name+"-conn"] = a.Name
		if readOnly {
			prodConn[a.Name+"-readonly"] = a.Name
		}
	}
	var hits []string
	add := func(secret string) {
		if a, ok := prodConn[secret]; ok && !slices.Contains(hits, a) {
			hits = append(hits, a)
		}
	}
	for _, sec := range env.Spec.EnvFromSecrets {
		add(sec)
	}
	for _, v := range env.Spec.EnvVars {
		if skr, ok := v.ValueFrom["secretKeyRef"].(map[string]any); ok {
			name, _ := skr["name"].(string)
			add(name)
		}
	}
	sort.Strings(hits)
	return hits, nil
}

// jobNameFor is JobName for image, keyed by its digest too when it is
// pinned: a tag pushed again is another image whose hook has not run.
func jobNameFor(envName string, image *kube.KusoImage) string {
	if image.Ref() == image.TagRef() {
		return JobName(envName, image.Repository, image.Tag)
	}
	return JobName(envName, image.Repository, image.Tag+"@"+image.Digest)
}

// JobName derives the per-(env, repository:tag) Job name. Exported so the
// build poller can reference it in CR annotations + the web layer can deep-
// link to logs without re-deriving.
func JobName(envName, repository, imageTag string) string {
	// A readable prefix from the tag PLUS a hash of the FULL tag. Taking
	// only tag[:12] used to erase the uniqueness nonce that synthetic refs
	// carry at the END (`<branch-slug>-<unixms36>`): for branch slugs ≳10
	// chars every deploy produced the same Job name, so Run()'s
	// already-succeeded fast-path skipped new migrations (or one failure
	// poisoned every redeploy for the TTL). The full-tag hash guarantees
	// distinct tags → distinct Job names regardless of length. The
	// repository is hashed too: app:1.4.0 → app-v2:1.4.0 is a different
	// image that needs its own migration run.
	safe := func(s string) string {
		return strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
				return r
			}
			return '-'
		}, strings.ToLower(s))
	}
	short := imageTag
	if len(short) > 12 {
		short = short[:12]
	}
	sum := sha256.Sum256([]byte(repository + ":" + imageTag))
	h := hex.EncodeToString(sum[:])[:8]
	name := fmt.Sprintf("%s-release-%s-%s", envName, safe(short), h)
	if len(name) > 63 {
		// Preserve the trailing hash (uniqueness) when truncating: drop
		// from the readable middle, not the end.
		keepTail := len("-" + h)
		name = name[:63-keepTail] + "-" + h
	}
	return strings.TrimRight(name, "-")
}

// buildJob renders the kube Job spec. The pod inherits the env's
// resolved envVars + envFromSecrets so the release command sees the
// same DATABASE_URL etc. that the running pods do.
func (r *Runner) buildJob(env *kube.KusoEnvironment, image *kube.KusoImage, name string, timeoutSec int32) *batchv1.Job {
	// Carry valueFrom (e.g. a `${{ addon.KEY }}` alias resolves to a
	// secretKeyRef). The deployment renders these via toYaml, so the running
	// pods get them — the release Job MUST too, or a release command that reads,
	// say, DATABASE_URI (aliased from the addon's DATABASE_URL) sees an empty
	// value and connects to localhost.
	podVars, podSecrets := kube.PodMounts(env)
	envVars := kube.CoreEnvVars(podVars)
	envFrom := make([]corev1.EnvFromSource, 0, len(podSecrets))
	for _, secret := range podSecrets {
		envFrom = append(envFrom, corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: secret},
				Optional:             ptrBool(true),
			},
		})
	}

	var pullSecrets []corev1.LocalObjectReference
	if image.PullSecret != "" {
		pullSecrets = []corev1.LocalObjectReference{{Name: image.PullSecret}}
	}

	podLabels := map[string]string{
		"kuso.sislelabs.com/role":    "release",
		kube.LabelReleaseEnv:         env.Name,
		"kuso.sislelabs.com/project": env.Spec.Project,
		"kuso.sislelabs.com/service": env.Spec.Service,
	}
	// Same egress as the env's own pods: a privateEgress service's hook
	// mounts the same DB credentials and must not reach the internet.
	for k, v := range kube.EgressLabels(env.Spec.PrivateEgress, env.Spec.PlatformAPIEgress) {
		podLabels[k] = v
	}
	// ISO-3: the Job runs the env's (for a preview, the PR's) code, so the
	// env-isolation policies must see it as that env, not as a legacy pod
	// that reaches everything in the project.
	for k, v := range kube.EnvIsolationLabels(env.Spec.EnvScope, kube.PodSecretNames(envVars, env.Spec.EnvFromSecrets)) {
		podLabels[k] = v
	}

	nodeSelector, affinity, tolerations := PlacementScheduling(env.Spec.Placement, image.RunsOn())
	fileVolumes, fileMounts := envFileVolumes(env)

	backoff := int32(0) // One shot — never retry a failed migration.
	parallelism := int32(1)
	completions := int32(1)

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: env.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":         "release-job",
				"app.kubernetes.io/managed-by":   "kuso-server",
				"kuso.sislelabs.com/project":     env.Spec.Project,
				"kuso.sislelabs.com/service":     env.Spec.Service,
				"kuso.sislelabs.com/env":         env.Name,
				"kuso.sislelabs.com/release-tag": kube.LabelValueOf(image.Tag),
				"kuso.sislelabs.com/role":        "release",
			},
			Annotations: map[string]string{"kuso.sislelabs.com/release-tag": image.Tag},
			OwnerReferences: []metav1.OwnerReference{
				{
					APIVersion:         "application.kuso.sislelabs.com/v1alpha1",
					Kind:               "KusoEnvironment",
					Name:               env.Name,
					UID:                env.UID,
					BlockOwnerDeletion: ptrBool(false),
					Controller:         ptrBool(false),
				},
			},
		},
		Spec: batchv1.JobSpec{
			ActiveDeadlineSeconds:   ptrInt64(int64(timeoutSec)),
			BackoffLimit:            &backoff,
			Parallelism:             &parallelism,
			Completions:             &completions,
			TTLSecondsAfterFinished: ptrInt32(86400), // Keep Job + pod 24h for log access.
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrBool(false),
					ImagePullSecrets:             pullSecrets,
					NodeSelector:                 nodeSelector,
					Affinity:                     affinity,
					Tolerations:                  tolerations,
					// wait-for-addons: a freshly-provisioned project addon
					// (postgres/redis/nats) may still be bootstrapping when
					// the build finishes and this release Job fires — and an
					// addon reconcile can briefly re-apply its Service (kube
					// reprograms iptables) so the ClusterIP momentarily
					// refuses connections. With backoffLimit=0 (we never
					// retry a genuinely-failed migration) a transient
					// not-ready DB would permanently fail the deploy. This
					// initContainer TCP-waits on the addon endpoints derived
					// from the release env (DATABASE_URL / REDIS_URL /
					// NATS_URL) so the migration only runs once the data
					// stores actually accept connections. Bounded by the
					// Job's activeDeadlineSeconds, so it can't hang forever.
					InitContainers: []corev1.Container{
						WaitForAddonsInitContainer(envVars, envFrom),
					},
					Containers: []corev1.Container{
						{
							Name:            "release",
							Image:           image.Ref(),
							Command:         env.Spec.Release.Command,
							Env:             envVars,
							EnvFrom:         envFrom,
							VolumeMounts:    fileMounts,
							SecurityContext: containerSecurityContext(env.Spec.SecurityContext),
							Resources: corev1.ResourceRequirements{
								Requests: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("100m"),
									corev1.ResourceMemory: resource.MustParse("256Mi"),
								},
								Limits: corev1.ResourceList{
									corev1.ResourceCPU:    resource.MustParse("1"),
									corev1.ResourceMemory: resource.MustParse("1Gi"),
								},
							},
						},
					},
					SecurityContext: &corev1.PodSecurityContext{
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					HostUsers: env.Spec.SecurityContext.PodHostUsers(),
					Volumes:   fileVolumes,
				},
			},
		},
	}
}

// poll waits for the Job to finish or timeout. Returns the terminal
// outcome. Polls every 2s — release Jobs are typically 10-60s, this
// keeps the apiserver load tiny while latency stays sub-3s.
func (r *Runner) poll(ctx context.Context, ns, jobName string, timeout time.Duration) (Result, error) {
	// Belt-and-braces upper bound. The Job's own activeDeadlineSeconds
	// is the primary timeout; this protects against a watch hang.
	overall := timeout + 30*time.Second
	deadline := time.Now().Add(overall)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		// Status read on a 2s loop for the whole migration window.
		// Informer when warm, live Get on a miss — the loop below
		// distinguishes NotFound, so a cold cache must not fake it.
		job, err := r.getJobCached(ctx, ns, jobName)
		if err != nil {
			return Result{JobName: jobName}, fmt.Errorf("get release job: %w", err)
		}
		for _, c := range job.Status.Conditions {
			switch c.Type {
			case batchv1.JobComplete:
				if c.Status == corev1.ConditionTrue {
					return Result{
						Outcome: OutcomeSucceeded,
						JobName: jobName,
					}, nil
				}
			case batchv1.JobFailureTarget:
				// Set at the deadline; JobFailed only once the pod has used
				// up its termination grace.
				if c.Status == corev1.ConditionTrue && c.Reason == batchv1.JobReasonDeadlineExceeded {
					return r.timedOut(ctx, ns, jobName, timeout), nil
				}
			case batchv1.JobFailed:
				if c.Status == corev1.ConditionTrue {
					if strings.EqualFold(c.Reason, "DeadlineExceeded") {
						return r.timedOut(ctx, ns, jobName, timeout), nil
					}
					res := Result{Outcome: OutcomeFailed, JobName: jobName, Message: c.Message}
					if code := r.exitCode(ctx, ns, jobName); code != 0 {
						res.ExitCode, res.Message = code, fmt.Sprintf("the command exited with code %d", code)
					}
					res.LogTail, res.LogTailLong = r.logTail(ctx, ns, jobName)
					return res, nil
				}
			}
		}
		if time.Now().After(deadline) {
			return r.timedOut(ctx, ns, jobName, timeout), nil
		}
		select {
		case <-ctx.Done():
			return Result{JobName: jobName}, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *Runner) timedOut(ctx context.Context, ns, jobName string, timeout time.Duration) Result {
	res := Result{Outcome: OutcomeTimedOut, JobName: jobName, Message: fmt.Sprintf("the release command did not finish within its timeout of %s", timeout)}
	res.LogTail, res.LogTailLong = r.logTail(ctx, ns, jobName)
	return res
}

// Logs returns a stream of the most recent release Job pod's logs for
// (env, repository:imageTag). Caller closes the stream. Returns ErrNoJob if
// the Job hasn't been created (or has been GC'd).
func (r *Runner) Logs(ctx context.Context, ns, envName, repository, imageTag string) (string, error) {
	jobName := JobName(envName, repository, imageTag)
	pods, err := r.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("job-name=%s", jobName),
	})
	if err != nil {
		return "", fmt.Errorf("list release pods: %w", err)
	}
	if len(pods.Items) == 0 {
		return "", ErrNoJob
	}
	// Pick the newest pod (Jobs with backoffLimit=0 should only ever
	// have one, but be defensive).
	pick := pods.Items[0]
	for _, p := range pods.Items[1:] {
		if p.CreationTimestamp.After(pick.CreationTimestamp.Time) {
			pick = p
		}
	}
	req := r.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pick.Name, &corev1.PodLogOptions{})
	stream, err := req.Stream(ctx)
	if err != nil {
		return "", fmt.Errorf("stream release logs: %w", err)
	}
	defer stream.Close()
	var b strings.Builder
	buf := make([]byte, 4096)
	for {
		n, rerr := stream.Read(buf)
		if n > 0 {
			b.Write(buf[:n])
		}
		if rerr != nil {
			break
		}
	}
	return b.String(), nil
}

// exitCode is how the release command ended, 0 when its pod is gone or never
// ran it.
func (r *Runner) exitCode(ctx context.Context, ns, jobName string) int32 {
	if r.Kube == nil || r.Kube.Clientset == nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pods, err := r.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + jobName})
	if err != nil {
		return 0
	}
	for i := range pods.Items {
		for _, cs := range pods.Items[i].Status.ContainerStatuses {
			if cs.Name == "release" && cs.State.Terminated != nil {
				return cs.State.Terminated.ExitCode
			}
		}
	}
	return 0
}

// logTail returns the last logTailLines (short) and logTailLongLines
// (long) non-empty lines of the newest release pod's "release"
// container. Best-effort: any error (pod GC'd, kubelet unreachable)
// yields "" and the caller falls back to the Job condition message.
// Bounded in time and bytes so a stuck log stream can't hold up marking
// the build.
func (r *Runner) logTail(ctx context.Context, ns, jobName string) (short, long string) {
	if r.Kube == nil || r.Kube.Clientset == nil {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	pods, err := r.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{
		LabelSelector: fmt.Sprintf("job-name=%s", jobName),
	})
	if err != nil || len(pods.Items) == 0 {
		return "", ""
	}
	pick := pods.Items[0]
	for _, p := range pods.Items[1:] {
		if p.CreationTimestamp.After(pick.CreationTimestamp.Time) {
			pick = p
		}
	}
	tail := int64(logTailLongLines * 2) // headroom for blank lines
	limit := int64(logTailLongBytes)
	stream, err := r.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pick.Name, &corev1.PodLogOptions{
		Container:  "release",
		TailLines:  &tail,
		LimitBytes: &limit,
	}).Stream(ctx)
	if err != nil {
		return "", ""
	}
	defer stream.Close()
	raw, err := io.ReadAll(io.LimitReader(stream, limit))
	if err != nil && len(raw) == 0 {
		return "", ""
	}
	return lastLines(string(raw), logTailLines), lastLines(string(raw), logTailLongLines)
}

// lastLines returns the last n non-empty lines of s, newline-joined.
func lastLines(s string, n int) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimRight(l, "\r \t"); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// ErrNoJob is returned by Logs when the release Job hasn't been
// created (or has been TTL-garbage-collected).
var ErrNoJob = errors.New("releaserun: no job for env+tag")

func ptrBool(b bool) *bool    { return &b }
func ptrInt32(i int32) *int32 { return &i }
func ptrInt64(i int64) *int64 { return &i }

// getJobCached reads a Job from the shared informer, falling back to a
// live Get. The fallback matters: the poll loop treats NotFound as a
// real terminal signal, so a cache gap must never be reported as one.
func (r *Runner) getJobCached(ctx context.Context, ns, name string) (*batchv1.Job, error) {
	if r.Kube != nil && r.Kube.Cache != nil {
		if job, ok := r.Kube.Cache.GetJob(ns, name); ok {
			return job, nil
		}
	}
	return r.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
}

// jobFailed reports whether a Job reached its terminal Failed condition.
func jobFailed(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// replaceFailedJob deletes a failed release Job (and its pods) and waits
// for the name to be free, so a retry can be created under it.
func (r *Runner) replaceFailedJob(ctx context.Context, ns, name string) error {
	bg := metav1.DeletePropagationBackground
	if err := r.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete failed release job: %w", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := r.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("failed release job %s still present after delete", name)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// containerSecurityContext is the release container's context: kuso's
// hardened default (drop ALL, no escalation) plus the env's opt-in
// relaxation, rendered the way kusoenvironment's deployment.yaml renders
// it for the app container. The hook runs the same image, so an image
// that drops root via setpriv/gosu needs the same capabilities here.
func containerSecurityContext(sc *kube.KusoSecurityContext) *corev1.SecurityContext {
	out := &corev1.SecurityContext{
		AllowPrivilegeEscalation: ptrBool(sc != nil && sc.AllowPrivilegeEscalation != nil && *sc.AllowPrivilegeEscalation),
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
	if sc != nil && sc.Capabilities != nil {
		for _, c := range sc.Capabilities.Add {
			out.Capabilities.Add = append(out.Capabilities.Add, corev1.Capability(c))
		}
	}
	return out
}
