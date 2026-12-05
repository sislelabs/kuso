package projects

import (
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"

	"kuso/server/internal/imagerelease"
	"kuso/server/internal/kube"
	"kuso/server/internal/rollout"
)

// applyGrace bounds how long a saved env change with no operator write
// after it counts as not yet applied. Shorter than drift's reconcileGrace:
// a waiter pays it in full for a change that renders no new pods.
const applyGrace = 45 * time.Second

// Values of status.rolloutPending. Wire strings: add, never rename.
const (
	rolloutApplying = "applying" // saved, but the Deployment still has the previous spec
	rolloutStarting = "starting" // applied; the new pods aren't available yet
)

const annPodSecretsRev = "kuso.sislelabs.com/secrets-rev"

func (s *Service) envRolloutPending(ns string, e *kube.KusoEnvironment, svc *kube.KusoService) string {
	if s.Kube == nil {
		return ""
	}
	dep, _ := s.Kube.Cache.GetDeployment(ns, e.Name)
	return rolloutPending(e, dep, svc, time.Now())
}

// ReleaseHookFailure says why the env's pending image isn't live, "" while
// its release hook has not failed.
func ReleaseHookFailure(e *kube.KusoEnvironment) string {
	if e.Spec.PendingImage == nil || e.Annotations[imagerelease.AnnFailedImage] == "" {
		return ""
	}
	why := "attempt " + e.Annotations[imagerelease.AnnFailedAttempts]
	if r := e.Annotations[imagerelease.AnnFailedReason]; r != "" {
		why = r + ", " + why
	}
	return fmt.Sprintf("the release hook of %s failed (%s); the previous image keeps serving", e.Spec.PendingImage.TagRef(), why)
}

// rolloutPending is "" once every pod the env wants runs its last change.
// Clients need it to wait for a deploy: status.state alone reads "running"
// in the seconds between a save and the operator applying it.
func rolloutPending(e *kube.KusoEnvironment, dep *appsv1.Deployment, svc *kube.KusoService, now time.Time) string {
	if svc != nil && readPropagation(svc).covers(e.Name) {
		return rolloutApplying
	}
	if e.Spec.Stopped {
		return ""
	}
	if e.Spec.PendingImage != nil && e.Spec.Kind != "preview" && ReleaseHookFailure(e) == "" {
		return rolloutApplying
	}
	if reconcilePending(*e, now) && now.Sub(lastSpecMutation(*e)) < applyGrace {
		return rolloutApplying
	}
	if dep == nil {
		return ""
	}
	if e.Spec.Image != nil && e.Spec.Image.Repository != "" {
		if _, pending := rollout.PendingApply(dep, e.Spec.Image.Ref()); pending {
			return rolloutApplying
		}
	}
	if e.Spec.SecretsRev != "" && dep.Spec.Template.Annotations[annPodSecretsRev] != e.Spec.SecretsRev {
		return rolloutApplying
	}
	if dep.Status.ObservedGeneration < dep.Generation {
		return rolloutApplying
	}
	want := int32(1)
	if dep.Spec.Replicas != nil {
		want = *dep.Spec.Replicas
	}
	if dep.Status.UpdatedReplicas < want || dep.Status.AvailableReplicas < want {
		return rolloutStarting
	}
	return ""
}
