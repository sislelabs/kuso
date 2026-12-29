package kube

import "time"

// AnnPromotedAt records when an env's current image went live. The build
// poller and rollback stamp it on promotion; runtime=image services stamp
// it when their image is set or changed, since they never pass through a
// build. The UI's "deployed N ago" reads it.
const AnnPromotedAt = "kuso.sislelabs.com/promoted-at"

// AnnPromotedBuild names the build an env currently runs. Written with
// AnnPromotedAt by promotion and rollback.
const AnnPromotedBuild = "kuso.sislelabs.com/promoted-build"

// AnnPendingBuild names the build spec.pendingImage came from; promotion
// turns it into AnnPromotedBuild.
const AnnPendingBuild = "kuso.sislelabs.com/pending-build"

// AnnOwnImage marks a non-production env of a runtime=image service that
// was deployed on its own: a service-wide image change leaves it alone.
const AnnOwnImage = "kuso.sislelabs.com/own-image"

// AnnPendingAt records when spec.pendingImage was asked for. Promotion turns
// it into AnnPromotedAt, so a hook's running time doesn't count as the
// deploy's age.
const AnnPendingAt = "kuso.sislelabs.com/pending-at"

// StampPromotedAt sets AnnPromotedAt on env to now.
func StampPromotedAt(env *KusoEnvironment, now time.Time) {
	stamp(env, AnnPromotedAt, now)
}

func stamp(env *KusoEnvironment, key string, at time.Time) {
	if env.Annotations == nil {
		env.Annotations = map[string]string{}
	}
	env.Annotations[key] = at.UTC().Format(time.RFC3339Nano)
}

// SetPendingImage puts img behind env's release hook. build names the kuso
// build it came from, "" when none.
func SetPendingImage(env *KusoEnvironment, img *KusoImage, build string, now time.Time) {
	env.Spec.PendingImage = img
	stamp(env, AnnPendingAt, now)
	delete(env.Annotations, AnnPendingBuild)
	if build != "" {
		env.Annotations[AnnPendingBuild] = build
	}
}

// ClearPendingImage drops what waits for env's release hook, if anything.
func ClearPendingImage(env *KusoEnvironment) {
	env.Spec.PendingImage = nil
	delete(env.Annotations, AnnPendingBuild)
	delete(env.Annotations, AnnPendingAt)
}

// PromotePending makes what waits for env's release hook its image. The
// deploy dates from when it was asked for.
func PromotePending(env *KusoEnvironment, now time.Time) {
	at := now
	if t, err := time.Parse(time.RFC3339Nano, env.Annotations[AnnPendingAt]); err == nil {
		at = t
	}
	if t, err := time.Parse(time.RFC3339Nano, env.Annotations[AnnPromotedAt]); err != nil || at.After(t) {
		StampPromotedAt(env, at)
	}
	if b := env.Annotations[AnnPendingBuild]; b != "" {
		env.Annotations[AnnPromotedBuild] = b
	}
	env.Spec.Image = env.Spec.PendingImage
	env.Spec.WaitScript = CurrentWaitScript
	ClearPendingImage(env)
}

// DeployedSince reports whether env was last asked for an image after t. A
// replayed or followed write of something decided at t must not undo it.
func DeployedSince(env *KusoEnvironment, t time.Time) bool {
	at, err := time.Parse(time.RFC3339Nano, LastDeployAt(env))
	return err == nil && !t.IsZero() && at.After(t)
}

// LastDeployAt is when the newest image of env was asked for, live or still
// behind its release hook; "" when never recorded.
func LastDeployAt(env *KusoEnvironment) string {
	live, pending := env.Annotations[AnnPromotedAt], env.Annotations[AnnPendingAt]
	if env.Spec.PendingImage == nil || pending == "" {
		return live
	}
	l, lerr := time.Parse(time.RFC3339Nano, live)
	p, perr := time.Parse(time.RFC3339Nano, pending)
	if perr != nil || (lerr == nil && l.After(p)) {
		return live
	}
	return pending
}
