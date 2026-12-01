package projects

import (
	"context"
	"errors"
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// envLockWait is how long a create or delete waits for the one before it, or
// for a volume backup or restore that is just being started.
var envLockWait = 10 * time.Second

const envLockAnswer = time.Second

// lockEnv keeps creating, deleting and starting a volume Job of one env (or
// env group) apart on every replica: a delete reclaims by name, so what it
// removes must not be the next env's. The lock volume Jobs take is the env's.
func (s *Service) lockEnv(ctx context.Context, ns, name string, op addonop.Op) (context.Context, func(), error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return ctx, func() {}, nil
	}
	guard := addonop.For(s.Kube)
	deadline := time.Now().Add(envLockWait)
	// The answer has to fit into the request.
	if end, ok := ctx.Deadline(); ok && end.Add(-envLockAnswer).Before(deadline) {
		deadline = end.Add(-envLockAnswer)
	}
	for {
		l, err := guard.Lock(ctx, ns, name, op, addonop.KeepTTL)
		if err == nil {
			held, stop := l.Keep(l.Holding(ctx))
			return held, func() { stop(); l.Release(ctx) }, nil
		}
		if !errors.Is(err, addonop.ErrBusy) {
			return ctx, nil, err
		}
		if time.Now().After(deadline) {
			return ctx, nil, fmt.Errorf("%w: %w", ErrConflict, err)
		}
		select {
		case <-ctx.Done():
			return ctx, nil, fmt.Errorf("%w: %w", ErrConflict, errors.Join(err, ctx.Err()))
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func envGroupLock(project, group string) string { return project + "-" + group + "-group" }

// beingRenamed reports whether svc is either side of an unfinished rename.
func beingRenamed(svc *kube.KusoService) bool {
	if svc.Annotations[kube.AnnotationRenamedTo] != "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, svc.Annotations[annRenameClaim])
	return err == nil && time.Since(at) < renameClaimTTL
}

// checkNotDeploying refuses a rename while an env is held, or while a deploy
// of the service is under way: its release hook is owned by the env that goes, and the image it ends
// with would be promoted to a name that no longer exists.
func (s *Service) checkNotDeploying(ctx context.Context, ns, project, service string, envs []kube.KusoEnvironment) error {
	for i := range envs {
		if envs[i].Annotations[kube.AnnVolumeHold] != "" {
			return fmt.Errorf("%w: a volume backup or restore keeps %s stopped; rename the service when it has finished", ErrConflict, envs[i].Name)
		}
		if envs[i].Spec.PendingImage != nil {
			return fmt.Errorf("%w: %s is being deployed; rename the service when that has finished", ErrConflict, envs[i].Name)
		}
	}
	list, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).List(ctx, metav1.ListOptions{
		LabelSelector: kube.LabelSelector(map[string]string{labelProject: project}),
	})
	if err != nil {
		return fmt.Errorf("list builds: %w", err)
	}
	fqn := serviceCRName(project, service)
	for i := range list.Items {
		b := &list.Items[i]
		spec, _ := b.Object["spec"].(map[string]any)
		if n := spec["service"]; n != fqn && n != service {
			continue
		}
		done, _ := spec["done"].(bool)
		switch phase := b.GetAnnotations()[builds.AnnBuildPhase]; phase {
		case "succeeded", "failed", "cancelled", "release-failed":
		default:
			if phase == "" && done {
				continue
			}
			return fmt.Errorf("%w: build %s of %s is in progress; rename the service when it has finished, or cancel it", ErrConflict, b.GetName(), service)
		}
	}
	return nil
}
