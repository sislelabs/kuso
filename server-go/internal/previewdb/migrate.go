package previewdb

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

// envNeedsMigrate reports whether this env should run a migration against the
// clone once everything is ready: it mounts the clone's conn secret AND has a
// release hook. It does NOT require an image — the image is promoted by the
// build poller asynchronously and can land after the seed completes, so the
// migrate path waits for it rather than skipping. Used to decide whether to
// wait for an image at all (vs. an env that never migrates: no release, or a
// different clone).
func envNeedsMigrate(e *kube.KusoEnvironment, cloneConn string) bool {
	if e.Spec.Release == nil || len(e.Spec.Release.Command) == 0 {
		return false
	}
	return containsString(e.Spec.EnvFromSecrets, cloneConn)
}

// ownHookMigratesSeed reports an env whose own release hook migrates the
// seeded database: the build poller runs hooks for every env but a preview,
// and with no image yet its first promotion comes after the seed.
func ownHookMigratesSeed(e *kube.KusoEnvironment) bool {
	return e.Spec.Kind != "preview" && (e.Spec.Image == nil || e.Spec.Image.Tag == "")
}

func containsString(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// buildMigrateJob renders the post-seed migration Job for one preview env
// against a freshly-(re)seeded clone. It runs the env's release command in the
// env's PR image, with the env's full envFrom mounted so DATABASE_URL resolves
// to the clone (the clone conn secret was swapped onto the env CR by the
// dispatcher).
//
// The Job name is keyed on the per-seed nonce (nowUnix), NOT on (env, image-
// tag): a close→reopen re-seeds the same image tag, and a tag-keyed name would
// fast-path to the stale prior run and skip re-migrating an already-wiped DB.
// A fresh nonce per seed guarantees the migration re-runs every time the DB is
// reset. One-shot (backoffLimit 0) — never retry a half-applied migration.
func buildMigrateJob(ns, project, cloneFQN string, env *kube.KusoEnvironment, ownerUID types.UID, nowUnix int64) *batchv1.Job {
	jobName := uniqueJobName(fmt.Sprintf("%s-migrate-%s", cloneFQN, env.Name), nowUnix)

	backoff := int32(0)
	one := int32(1)
	ttl := int32(86400) // keep 24h for log access; resync nonces keep names unique

	var owners []metav1.OwnerReference
	if ownerUID != "" {
		blockFalse := false
		controllerFalse := false
		owners = append(owners, metav1.OwnerReference{
			APIVersion:         "application.kuso.sislelabs.com/v1alpha1",
			Kind:               "KusoAddon",
			Name:               cloneFQN,
			UID:                ownerUID,
			BlockOwnerDeletion: &blockFalse,
			Controller:         &controllerFalse,
		})
	}

	podVars, podSecrets := kube.PodMounts(env)
	envFrom := make([]corev1.EnvFromSource, 0, len(podSecrets))
	for _, secret := range podSecrets {
		envFrom = append(envFrom, corev1.EnvFromSource{
			SecretRef: &corev1.SecretEnvSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: secret},
				Optional:             ptrBool(true),
			},
		})
	}
	// Preserve valueFrom (addon-aliased secretKeyRefs) — see kube.CoreEnvVars.
	// Without this the post-seed migrate against the preview-DB clone reads an
	// empty DATABASE_URI and falls back to localhost.
	envVars := kube.CoreEnvVars(podVars)
	podLabels := map[string]string{
		"kuso.sislelabs.com/role":    "preview-migrate",
		"kuso.sislelabs.com/project": project,
	}
	for k, v := range kube.EgressLabels(env.Spec.PrivateEgress, env.Spec.PlatformAPIEgress) {
		podLabels[k] = v
	}
	// The pod runs the PR's code: label it as the preview (its env scope,
	// preview-pr-N, plus its addon subscriptions) so the env-isolation
	// policies admit it to its own clone and to nothing of production's.
	scope := env.Spec.EnvScope
	if scope == "" {
		scope = env.Labels[kube.LabelEnv]
	}
	if scope == "" {
		scope = env.Name
	}
	for k, v := range kube.EnvIsolationLabels(scope, kube.PodSecretNames(envVars, env.Spec.EnvFromSecrets)) {
		podLabels[k] = v
	}

	nodeSelector, affinity, tolerations := releaserun.PlacementScheduling(env.Spec.Placement, env.Spec.Image.RunsOn())

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:            jobName,
			Namespace:       ns,
			OwnerReferences: owners,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":   "kuso-server",
				"kuso.sislelabs.com/role":        "preview-migrate",
				"kuso.sislelabs.com/project":     project,
				"kuso.sislelabs.com/env":         env.Name,
				"kuso.sislelabs.com/clone-addon": addons.ShortName(project, cloneFQN),
			},
			Annotations: map[string]string{
				migrateNonceAnnotation: strconv.FormatInt(nowUnix, 10),
				migrateImageAnnotation: env.Spec.Image.Tag,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			Completions:             &one,
			Parallelism:             &one,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrBool(false),
					NodeSelector:                 nodeSelector,
					Affinity:                     affinity,
					Tolerations:                  tolerations,
					// TCP-wait on the clone DB before migrating — the clone
					// StatefulSet's ClusterIP transiently refuses connections
					// while it comes up / reconciles its Service. With
					// backoffLimit=0 a connection-refused would otherwise
					// permanently fail the migrate. Shared with the release Job.
					InitContainers: []corev1.Container{
						releaserun.WaitForAddonsInitContainer(envVars, envFrom),
					},
					Containers: []corev1.Container{
						{
							Name:    "migrate",
							Image:   fmt.Sprintf("%s:%s", env.Spec.Image.Repository, env.Spec.Image.Tag),
							Command: env.Spec.Release.Command,
							Env:     envVars,
							EnvFrom: envFrom,
							SecurityContext: &corev1.SecurityContext{
								AllowPrivilegeEscalation: ptrBool(false),
								Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
							},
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
				},
			},
		},
	}
}

func ptrBool(b bool) *bool { return &b }

// Annotations that identify which run a migrate Job belongs to, so an
// AlreadyExists is only adopted when the existing Job is this same run.
const (
	migrateNonceAnnotation = "kuso.sislelabs.com/migrate-nonce"
	migrateImageAnnotation = "kuso.sislelabs.com/migrate-image-tag"
)

var errOtherRun = errors.New("a migrate job of that name belongs to a different run")

// createMigrateJob creates job, or adopts an existing Job of the same name
// when it is the same run (same nonce and image tag) — a dedupe, whose
// outcome the caller can wait on. Any other existing Job is an error: its
// result says nothing about whether THIS migration ran. A migration of the
// same env still running (left by a previous process) is waited out first.
func (c *Cloner) createMigrateJob(ctx context.Context, ns string, job *batchv1.Job) error {
	same := map[string]string{
		"kuso.sislelabs.com/role":        job.Labels["kuso.sislelabs.com/role"],
		"kuso.sislelabs.com/clone-addon": job.Labels["kuso.sislelabs.com/clone-addon"],
		"kuso.sislelabs.com/env":         job.Labels["kuso.sislelabs.com/env"],
	}
	prev, err := c.runningJobName(ctx, ns, same)
	if err != nil {
		return err
	}
	if prev != "" && prev != job.Name {
		_ = c.waitForJobComplete(ctx, ns, prev, 10*time.Minute)
		if still, err := c.runningJobName(ctx, ns, same); err != nil || still != "" {
			return fmt.Errorf("migrate job %s is still running (%v)", prev, err)
		}
	}
	_, err = c.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err == nil {
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	existing, gerr := c.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, job.Name, metav1.GetOptions{})
	if gerr != nil {
		return fmt.Errorf("migrate job %s exists but can't be read: %w", job.Name, gerr)
	}
	for _, k := range []string{migrateNonceAnnotation, migrateImageAnnotation} {
		if existing.Annotations[k] != job.Annotations[k] {
			return fmt.Errorf("%w: %s (%s %q, want %q)",
				errOtherRun, job.Name, k, existing.Annotations[k], job.Annotations[k])
		}
	}
	return nil
}

// runningJobName returns the newest unfinished, undeleted Job matching
// labels, or "".
func (c *Cloner) runningJobName(ctx context.Context, ns string, labels map[string]string) (string, error) {
	jobs, err := c.Kube.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(labels)})
	if err != nil {
		return "", fmt.Errorf("list jobs: %w", err)
	}
	var newest *batchv1.Job
	for i := range jobs.Items {
		j := &jobs.Items[i]
		finished := slices.ContainsFunc(j.Status.Conditions, func(cond batchv1.JobCondition) bool {
			return (cond.Type == batchv1.JobComplete || cond.Type == batchv1.JobFailed) && cond.Status == corev1.ConditionTrue
		})
		if finished || j.Status.Succeeded > 0 || j.DeletionTimestamp != nil {
			continue
		}
		if newest == nil || j.CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = j
		}
	}
	if newest == nil {
		return "", nil
	}
	return newest.Name, nil
}

// uniqueJobName returns "<prefix>-<nonce>" within kube's 63-char name limit.
// When that is too long the PREFIX is cut, never the nonce: cutting the
// tail dropped the nonce, so a later run reused the previous Job's name,
// hit AlreadyExists, and "observed" the old, finished Job as its own. The
// cut name gets a short hash of the full prefix so two prefixes that only
// differ past the cut stay distinct.
func uniqueJobName(prefix string, nonce int64) string {
	const maxLen = 63
	plain := fmt.Sprintf("%s-%d", prefix, nonce)
	if len(plain) <= maxLen {
		return plain
	}
	sum := sha256.Sum256([]byte(prefix))
	suffix := hex.EncodeToString(sum[:3]) + "-" + strconv.FormatInt(nonce, 36)
	cut := strings.TrimRight(prefix[:maxLen-len(suffix)-1], "-.")
	return cut + "-" + suffix
}

// tryAcquireSeed returns true if no seed+migrate is already in flight for this
// clone, marking it in-flight. ensurePreviewEnv calls EnsurePRAddons once per
// service, so without this guard every service that shares a DB addon would
// spawn its own seed+migrate goroutine for the SAME clone — producing
// redundant seed Jobs and migrate Jobs per reopen (observed: 3). The first
// caller wins; the rest skip. releaseSeed clears the flag when the
// seed+migrate finishes, so a later genuine resync can run again.
func (c *Cloner) tryAcquireSeed(cloneFQN string) bool {
	c.seedMu.Lock()
	defer c.seedMu.Unlock()
	if c.seedInFlight[cloneFQN] {
		return false
	}
	if c.seedInFlight == nil {
		c.seedInFlight = map[string]bool{}
	}
	c.seedInFlight[cloneFQN] = true
	return true
}

// holdClone takes a clone for seeding or migrating across replicas, on top of
// tryAcquireSeed. release frees the in-process flag too. A seed that this
// server's shutdown cut off is left marked for ResumeAbandonedSeeds.
func (c *Cloner) holdClone(ctx context.Context, ns, cloneFQN string) (_ context.Context, release func(), ok bool) {
	if !c.tryAcquireSeed(cloneFQN) {
		return ctx, nil, false
	}
	if c.Kube == nil || c.Kube.Clientset == nil {
		return ctx, func() { c.releaseSeed(cloneFQN) }, true
	}
	lock, err := addonop.For(c.Kube).Lock(ctx, ns, cloneFQN, addonop.Restore, addonop.KeepTTL)
	if err != nil {
		c.releaseSeed(cloneFQN)
		if !errors.Is(err, addonop.ErrBusy) {
			c.Logger.Warn("preview db: lock clone", "clone", cloneFQN, "ns", ns, "err", err)
		}
		return ctx, nil, false
	}
	outer := ctx
	ctx, stop := lock.Keep(lock.Holding(ctx))
	ctx, stopWatch := c.untilCloneGone(ctx, ns, cloneFQN)
	return ctx, func() {
		stopWatch()
		stop()
		if outer.Err() != nil || c.BaseCtx.Err() != nil {
			lock.Abandon(outer)
		} else {
			lock.Release(outer)
		}
		c.releaseSeed(cloneFQN)
	}, true
}

// cloneGonePoll is how often work on a clone checks that it still exists.
const cloneGonePoll = 2 * time.Second

// untilCloneGone ends ctx once the clone is deleted: a closed PR drops its
// clone whatever runs on it, and work left waiting for it would keep the lock
// a reopened PR needs. A clone not seen yet may be too new for the cache.
func (c *Cloner) untilCloneGone(ctx context.Context, ns, cloneFQN string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		t := time.NewTicker(cloneGonePoll)
		defer t.Stop()
		var uid types.UID
		seen := false
		for {
			a, err := c.Kube.GetKusoAddon(ctx, ns, cloneFQN)
			switch {
			case err == nil && !seen:
				uid, seen = a.UID, true
			case seen && (apierrors.IsNotFound(err) || err == nil && a.UID != uid):
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return ctx, cancel
}

func (c *Cloner) releaseSeed(cloneFQN string) {
	c.seedMu.Lock()
	defer c.seedMu.Unlock()
	delete(c.seedInFlight, cloneFQN)
}

// migrateAfterSeed runs the release-hook migration against a freshly-(re)seeded
// clone, for every preview env in this PR that uses the clone. It is called
// from seedAsync AFTER the seed Job completes, so the migration always lands on
// top of the seeded schema (the seed's `pg_dump --clean` drops+recreates
// tables, so migrating before the seed would be wiped). This is the single
// owner of preview migrations — the build poller skips release Jobs for
// preview envs (see builds.Poller).
//
// Best-effort per env: a failed migration is logged (the preview still boots,
// just un-migrated, same contract as the seed). nonce is the seed's nowUnix so
// each (re)seed produces a distinct, non-deduped migrate Job.
func (c *Cloner) migrateAfterSeed(ctx context.Context, ns, project string, envScope string, cloneFQN string, nonce int64) {
	envs, err := c.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{
		kube.LabelEnv: envScope,
	})
	if err != nil {
		c.Logger.Warn("preview migrate: list envs", "clone", cloneFQN, "scope", envScope, "err", err)
		return
	}
	// Envs that SHOULD migrate against this clone (mount it + have a release
	// hook) — regardless of whether the image has landed yet. The build
	// poller promotes the image asynchronously and it can land AFTER the seed
	// completes, so we wait for it below rather than skipping the env.
	conn := addons.ConnSecretName(cloneFQN)
	var targets []kube.KusoEnvironment
	for i := range envs {
		if envNeedsMigrate(&envs[i], conn) {
			targets = append(targets, envs[i])
		}
	}
	if len(targets) == 0 {
		return // no service uses this clone with a release hook
	}

	var ownerUID types.UID
	if clone, err := c.Kube.GetKusoAddon(ctx, ns, cloneFQN); err == nil && clone != nil {
		ownerUID = clone.UID
	}

	// A preview that was already up is on its previous push's image here; the
	// new one lands when its build finishes and needs its migration too.
	migrated := map[string]string{}
	unsure := map[string]migrateTry{}
	defer func() {
		if ctx.Err() == nil && slices.ContainsFunc(targets, func(e kube.KusoEnvironment) bool { return e.Spec.Kind == "preview" }) {
			c.migrateOnImageAfter(ns, project, envScope, cloneFQN, migrated, unsure)
		}
	}()
	for i := range targets {
		if ownHookMigratesSeed(&targets[i]) {
			// Waiting here would keep the clone's restore lock, which that
			// release hook needs: each would wait on the other.
			c.Logger.Info("preview migrate: left to the env's release hook on its first deploy",
				"env", targets[i].Name, "clone", cloneFQN)
			continue
		}
		// Wait for the env's image to be promoted before migrating — the
		// build poller stamps spec.image asynchronously and it may not be
		// present yet when the seed finishes. Re-fetch the env CR until the
		// image lands (bounded); skip if it never does.
		env := c.waitForEnvImage(ctx, ns, targets[i].Name, 10*time.Minute)
		if env == nil {
			c.Logger.Warn("preview migrate: env image never promoted; skipping",
				"env", targets[i].Name, "clone", cloneFQN)
			continue
		}
		mounted, err := c.Kube.RenewUnsetMounts(ctx, env)
		if err != nil {
			c.Logger.Warn("preview migrate: settle mounts", "env", env.Name, "clone", cloneFQN, "err", err)
			continue
		}
		job := buildMigrateJob(ns, project, cloneFQN, mounted, ownerUID, nonce)
		if err := c.createMigrateJob(ctx, ns, job); err != nil {
			c.Logger.Warn("preview migrate: create job", "env", env.Name, "clone", cloneFQN, "err", err)
			if !errors.Is(err, errOtherRun) {
				unsure[env.Name] = migrateTry{tag: env.Spec.Image.Tag, nonce: nonce}
			}
			continue
		}
		migrated[env.Name] = env.Spec.Image.Tag
		if err := c.waitForJobComplete(ctx, ns, job.Name, 10*time.Minute); err != nil {
			c.Logger.Warn("preview migrate failed", "env", env.Name, "clone", cloneFQN, "job", job.Name, "err", err)
			continue
		}
		c.Logger.Info("preview migrate applied", "env", env.Name, "clone", cloneFQN, "job", job.Name)
	}
}

// waitForEnvImage re-fetches the env CR until spec.image.tag is set (the build
// poller promoted it), or returns nil on timeout. Returns the env with the
// image so the caller can build the migrate Job against the PR image.
func (c *Cloner) waitForEnvImage(ctx context.Context, ns, envName string, timeout time.Duration) *kube.KusoEnvironment {
	deadline := time.Now().Add(timeout)
	for {
		env, err := c.Kube.GetKusoEnvironment(ctx, ns, envName)
		if err == nil && env != nil && env.Spec.Image != nil && env.Spec.Image.Tag != "" {
			return env
		}
		if time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(3 * time.Second):
		}
	}
}

// waitForJobComplete polls until the Job reaches JobComplete, or returns an
// error if it fails or the timeout elapses.
func (c *Cloner) waitForJobComplete(ctx context.Context, ns, jobName string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		job, err := c.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, jobName, metav1.GetOptions{})
		if err == nil {
			for _, cond := range job.Status.Conditions {
				if cond.Type == batchv1.JobComplete && cond.Status == corev1.ConditionTrue {
					return nil
				}
				if cond.Type == batchv1.JobFailed && cond.Status == corev1.ConditionTrue {
					return fmt.Errorf("migrate job failed: %s", cond.Message)
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("migrate job %s did not complete within %s", jobName, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// migrateWatchWindow bounds how long a push waits for its build to be
// promoted before giving up on migrating it.
const migrateWatchWindow = 45 * time.Minute

const migrateWatchEvery = 10 * time.Second

// startMigrateOnNewImage runs the release hook against an existing (kept,
// not re-seeded) preview clone each time a preview env that mounts it gets a
// new image. The build poller never runs release Jobs for preview envs, so
// without this a push that skips the re-seed would deploy un-migrated. One
// watcher per clone: a newer push cancels the previous one and restarts the
// window.
func (c *Cloner) startMigrateOnNewImage(ns, project, envScope, cloneFQN string) {
	if c.Kube == nil || c.Kube.Clientset == nil || c.BaseCtx == nil {
		return
	}
	c.migrateOnImageAfter(ns, project, envScope, cloneFQN, c.migrateTargetTags(c.BaseCtx, ns, envScope, cloneFQN), nil)
}

// migrateTry is a migrate Job whose create failed. The Job may exist all the
// same (the call timed out), so a retry reuses its nonce and adopts it instead
// of running the migration a second time.
type migrateTry struct {
	tag   string
	nonce int64
}

// migrateOnImageAfter is startMigrateOnNewImage counting from baseline, the
// env name -> image tag already migrated. unsure holds the envs whose Job
// create failed, by name.
func (c *Cloner) migrateOnImageAfter(ns, project, envScope, cloneFQN string, baseline map[string]string, unsure map[string]migrateTry) {
	if c.Kube == nil || c.Kube.Clientset == nil || c.BaseCtx == nil {
		return
	}
	ctx, cancel := context.WithTimeout(c.BaseCtx, migrateWatchWindow)
	c.seedMu.Lock()
	if prev := c.migrateWatch[cloneFQN]; prev != nil {
		prev()
	}
	if c.migrateWatch == nil {
		c.migrateWatch = map[string]context.CancelFunc{}
	}
	c.migrateWatch[cloneFQN] = cancel
	c.seedMu.Unlock()

	go func() {
		defer cancel()
		c.watchAndMigrate(ctx, ns, project, envScope, cloneFQN, baseline, unsure, cmp.Or(c.migrateEvery, migrateWatchEvery))
	}()
}

// migrateTargetTags snapshots env name -> current image tag for every env in
// scope that mounts the clone and has a release hook.
func (c *Cloner) migrateTargetTags(ctx context.Context, ns, envScope, cloneFQN string) map[string]string {
	out := map[string]string{}
	envs, err := c.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelEnv: envScope})
	if err != nil {
		c.Logger.Warn("preview migrate: list envs", "clone", cloneFQN, "scope", envScope, "err", err)
		return out
	}
	conn := addons.ConnSecretName(cloneFQN)
	for i := range envs {
		if !envNeedsMigrate(&envs[i], conn) {
			continue
		}
		tag := ""
		if envs[i].Spec.Image != nil {
			tag = envs[i].Spec.Image.Tag
		}
		out[envs[i].Name] = tag
	}
	return out
}

// watchAndMigrate polls until ctx ends, running a migrate Job for each target
// env whose image tag moved off its baseline.
func (c *Cloner) watchAndMigrate(ctx context.Context, ns, project, envScope, cloneFQN string, baseline map[string]string, unsure map[string]migrateTry, every time.Duration) {
	if unsure == nil {
		unsure = map[string]migrateTry{}
	}
	var ownerUID types.UID
	var before []string
	if clone, err := c.Kube.GetKusoAddon(ctx, ns, cloneFQN); err == nil && clone != nil {
		ownerUID = clone.UID
		if before, err = c.migratedFirst(ctx, ns, project, clone); err != nil {
			c.Logger.Warn("preview migrate: list clones", "clone", cloneFQN, "scope", envScope, "err", err)
			return
		}
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
		envs, err := c.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelEnv: envScope})
		if err != nil {
			continue
		}
		conn := addons.ConnSecretName(cloneFQN)
		for i := range envs {
			env := &envs[i]
			if !envNeedsMigrate(env, conn) || env.Spec.Image == nil || env.Spec.Image.Tag == "" {
				continue
			}
			if slices.ContainsFunc(before, func(c string) bool { return slices.Contains(env.Spec.EnvFromSecrets, c) }) {
				continue
			}
			if env.Spec.Image.Tag == baseline[env.Name] {
				continue
			}
			mounted, err := c.Kube.RenewUnsetMounts(ctx, env)
			if err != nil {
				c.Logger.Warn("preview migrate: settle mounts", "env", env.Name, "clone", cloneFQN, "err", err)
				continue
			}
			try := unsure[env.Name]
			if try.tag != env.Spec.Image.Tag {
				try = migrateTry{tag: env.Spec.Image.Tag, nonce: time.Now().Unix()}
			}
			job := buildMigrateJob(ns, project, cloneFQN, mounted, ownerUID, try.nonce)
			if err := c.createMigrateJob(ctx, ns, job); err != nil {
				c.Logger.Warn("preview migrate: create job", "env", env.Name, "clone", cloneFQN, "err", err)
				if errors.Is(err, errOtherRun) {
					try = migrateTry{}
				}
				unsure[env.Name] = try
				continue
			}
			baseline[env.Name] = try.tag
			if err := c.waitForJobComplete(ctx, ns, job.Name, 10*time.Minute); err != nil {
				c.Logger.Warn("preview migrate failed", "env", env.Name, "clone", cloneFQN, "job", job.Name, "err", err)
				continue
			}
			c.Logger.Info("preview migrate applied", "env", env.Name, "clone", cloneFQN, "job", job.Name)
		}
	}
}

// migratedFirst is the conns of the same env's clones that run the release
// hook in clone's place for an env mounting both: the hook runs once. A
// postgres clone always does, since it may have to wait for a seed.
func (c *Cloner) migratedFirst(ctx context.Context, ns, project string, clone *kube.KusoAddon) ([]string, error) {
	if clone.Spec.Kind == "postgres" {
		return nil, nil
	}
	all, err := c.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{kube.LabelProject: project, kube.LabelEnv: clone.Labels[kube.LabelEnv]})
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range all {
		a := &all[i]
		if a.Spec.Kind == "postgres" || ((a.Spec.Kind == "mysql" || a.Spec.Kind == "mongodb") && a.Name < clone.Name) {
			out = append(out, addons.ConnSecretName(a.Name))
		}
	}
	return out, nil
}
