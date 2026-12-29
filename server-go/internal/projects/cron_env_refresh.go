package projects

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
)

// refreshServiceCrons re-stamps env + envFromSecrets on every service cron
// from the env it follows: the env of the service labelled with the cron's
// envScope (kube.CronSourceEnv), so a staging cron never picks up
// production's mounts. Crons snapshot both at create and were otherwise
// only refreshed when a build promoted a NEW image tag, so an env var,
// secret mount or addon change never reached the nightly job. The image
// is left alone (build promotion / `kuso cron sync` own it, and pinImage
// pins it), so pinned crons get the env refresh too.
func (s *Service) refreshServiceCrons(ctx context.Context, ns, project, service string) error {
	short := kube.ServiceShort(project, service)
	fqn := serviceCRName(project, short)
	list, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	var errs []error
	for i := range list {
		c := &list[i]
		if c.Spec.Project != project || (c.Spec.Kind != "" && c.Spec.Kind != "service") {
			continue
		}
		if c.Spec.Service != fqn && c.Spec.Service != short {
			continue
		}
		src, err := s.Kube.CronSourceEnv(ctx, ns, project, c)
		if kube.IsNotFoundOrNotOwned(err) || errors.Is(err, kube.ErrEnvNotFound) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("cron %s: resolve env: %w", c.Name, err))
			continue
		}
		if !kube.MountsUnsetCopies(c.Annotations) && slices.Equal(c.Spec.EnvFromSecrets, src.Spec.EnvFromSecrets) && reflect.DeepEqual(c.Spec.Env, crons.EnvForCron(src.Spec.EnvVars)) &&
			maps.Equal(c.Annotations, kube.WithUnsetMounts(c.Annotations, src)) {
			continue
		}
		if _, uerr := s.Kube.UpdateKusoCronWithRetry(ctx, ns, c.Name, func(live *kube.KusoCron) error {
			// Re-read under the cron's resourceVersion so two refreshes
			// can't leave the older env behind.
			env, err := s.Kube.GetKusoEnvironment(ctx, ns, src.Name)
			if err != nil {
				return err
			}
			live.Annotations = kube.WithUnsetMounts(live.Annotations, env)
			live.Spec.EnvFromSecrets = slices.Clone(env.Spec.EnvFromSecrets)
			live.Spec.Env = crons.EnvForCron(env.Spec.EnvVars)
			return nil
		}); uerr != nil {
			errs = append(errs, fmt.Errorf("update cron %s: %w", c.Name, uerr))
		}
	}
	return errors.Join(errs...)
}

// RefreshProjectCrons is refreshServiceCrons for every service of project
// that has crons.
func (s *Service) RefreshProjectCrons(ctx context.Context, project string) error {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	list, err := s.Kube.ListProjectCrons(ctx, ns, project)
	if err != nil {
		return fmt.Errorf("list crons: %w", err)
	}
	done := map[string]bool{}
	var errs []error
	for i := range list {
		short := kube.ServiceShort(project, list[i].Spec.Service)
		if !list[i].Spec.InheritsService() || short == "" || done[short] {
			continue
		}
		done[short] = true
		if err := s.refreshServiceCrons(ctx, ns, project, short); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
