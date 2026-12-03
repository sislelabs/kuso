package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// An addon in the recycle bin is stopped. Left mounted, every pod and run
// of its services waits on a host that no longer answers (a run's
// wait-for-addons init sits out its whole budget). So putting one in the
// bin unmounts it; its services keep their subscription, and the envs that
// mounted it are recorded on the addon so a restore mounts it back exactly
// there.

// annBinMounts, on an addon in the bin, maps each env that mounted its conn
// Secret to the conn's position in the env's envFromSecrets.
const annBinMounts = kube.LabelPrefix + "in-bin-mounts"

// detachedInBin: the addon is in the bin on its own and was unmounted, so a
// refresh treats it as gone. An addon stopped with its project or env group
// keeps its mounts: those come back with the rest, with nothing to redo.
func detachedInBin(a *kube.KusoAddon) bool {
	return kube.InBin(a.Annotations) && a.Annotations[annBinMounts] != "" && a.Labels[kube.LabelEnv] == ""
}

// binnedMounts maps each env to the conns of the detached addons it
// mounted before they went to the bin.
func binnedMounts(list []kube.KusoAddon) map[string][]string {
	out := map[string][]string{}
	for i := range list {
		if !detachedInBin(&list[i]) {
			continue
		}
		var at map[string]int
		if json.Unmarshal([]byte(list[i].Annotations[annBinMounts]), &at) != nil {
			continue
		}
		for env := range at {
			out[env] = append(out[env], connSecretName(list[i].Name))
		}
	}
	return out
}

// DetachBinned unmounts project's addon fqn, already marked as in the bin,
// from every env, after recording where it was mounted.
func (s *Service) DetachBinned(ctx context.Context, project, fqn string) error {
	ns := s.nsFor(ctx, project)
	u, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Get(ctx, fqn, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read addon: %w", err)
	}
	// An env's own copy replaces the project's addon in that env: unmounted,
	// the env would mount the original, usually production, in its place.
	if u.GetLabels()[kube.LabelEnv] != "" {
		return nil
	}
	// Recorded already (a retried move): the envs no longer show it.
	if u.GetAnnotations()[annBinMounts] == "" {
		envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: project})
		if err != nil {
			return fmt.Errorf("list envs: %w", err)
		}
		conn := connSecretName(fqn)
		at := map[string]int{}
		for i := range envs {
			if j := slices.Index(envs[i].Spec.EnvFromSecrets, conn); j >= 0 {
				at[envs[i].Name] = j
			}
		}
		raw, err := json.Marshal(at)
		if err != nil {
			return err
		}
		if err := s.annotateAddon(ctx, ns, fqn, string(raw)); err != nil {
			return fmt.Errorf("record the addon's mounts: %w", err)
		}
	}
	owed, err := s.oweMounts(ctx, project)
	if err != nil {
		return err
	}
	return s.settleMounts(ctx, project, owed, func(ctx context.Context) error { return s.refreshEnvSecrets(ctx, project) })
}

// RemountRestored mounts project's addon fqn, just taken out of the bin,
// back on the envs DetachBinned recorded, at the position it had. The
// refresh after it drops it again wherever the env's service has stopped
// subscribing since. A no-op for an addon that was never detached.
func (s *Service) RemountRestored(ctx context.Context, project, fqn string) error {
	ns := s.nsFor(ctx, project)
	u, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Get(ctx, fqn, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read addon: %w", err)
	}
	raw := u.GetAnnotations()[annBinMounts]
	if raw == "" || kube.InBin(u.GetAnnotations()) {
		return nil
	}
	var at map[string]int
	if err := json.Unmarshal([]byte(raw), &at); err != nil {
		slog.WarnContext(ctx, "addon restore: unreadable record of its mounts; mounting it by subscription", "addon", fqn, "err", err)
	}
	conn := connSecretName(fqn)
	var errs []error
	for _, env := range slices.Sorted(maps.Keys(at)) {
		_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, env, func(live *kube.KusoEnvironment) error {
			if slices.Contains(live.Spec.EnvFromSecrets, conn) {
				return kube.ErrAbortRetry
			}
			i := min(max(at[env], 0), len(live.Spec.EnvFromSecrets))
			live.Spec.EnvFromSecrets = slices.Insert(slices.Clone(live.Spec.EnvFromSecrets), i, conn)
			return nil
		})
		if err != nil && !errors.Is(err, kube.ErrAbortRetry) && !apierrors.IsNotFound(err) {
			errs = append(errs, fmt.Errorf("env %s: %w", env, err))
		}
	}
	if len(errs) > 0 {
		// Keep the record so a second restore attempt can finish.
		return errors.Join(errs...)
	}
	if err := s.annotateAddon(ctx, ns, fqn, nil); err != nil {
		slog.WarnContext(ctx, "addon restore: clear the record of its mounts", "addon", fqn, "err", err)
	}
	owed, err := s.oweMounts(ctx, project)
	if err != nil {
		return err
	}
	return s.settleMounts(ctx, project, owed, func(ctx context.Context) error { return s.refreshEnvSecrets(ctx, project) })
}

// annotateAddon sets annBinMounts on the addon; nil removes it.
func (s *Service) annotateAddon(ctx context.Context, ns, fqn string, val any) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{annBinMounts: val}}})
	if err != nil {
		return err
	}
	_, err = s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Patch(ctx, fqn, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}
