package projects

import (
	"context"
	"fmt"
	"log/slog"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// checkUnsettable refuses to unset what the chart gives every pod itself.
func checkUnsettable(env *kube.KusoEnvironment, names []string) error {
	for _, n := range names {
		if n == "KUSO_PUBLIC_ENV" || n == "PORT" && env.Spec.Runtime != "worker" {
			return fmt.Errorf("%w: kuso sets %s in every container itself, so an environment can't go without it", ErrInvalid, n)
		}
	}
	return nil
}

// renewUnsetMounts keeps the Secret copies of environments with unset
// variables level with their originals, which the addon charts and other
// tools also write.
func (s *Service) renewUnsetMounts(ctx context.Context) {
	envs, err := s.Kube.ListKusoEnvironmentsFiltered(ctx, "", "", func(u *unstructured.Unstructured) bool {
		names, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "overrides", "varsUnset")
		return names != nil
	})
	if err != nil {
		slog.WarnContext(ctx, "unset variables: list environments", "err", err)
		return
	}
	for i := range envs {
		env := &envs[i]
		if len(env.UnsetVars()) == 0 || env.DeletionTimestamp != nil {
			continue
		}
		updated, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, env.Namespace, env.Name, func(*kube.KusoEnvironment) error { return nil })
		if err == nil && updated.ResourceVersion != env.ResourceVersion {
			err = s.refreshServiceCrons(ctx, env.Namespace, env.Spec.Project, env.Spec.Service)
		}
		if err != nil {
			slog.WarnContext(ctx, "unset variables: renew what the environment mounts", "env", env.Name, "err", err)
		}
	}
}
