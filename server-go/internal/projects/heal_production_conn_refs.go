package projects

import (
	"context"
	"log/slog"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// HealProductionConnRefs drops the variables an isolated named environment
// holds into a production addon it doesn't mount, which every write now
// withholds (ISO-R6-1): before, a variable could reach production's
// ClickHouse, buckets or external databases from an environment that owns
// its addons. Environments that share production keep theirs. Idempotent;
// failures are logged and don't block boot.
func (s *Service) HealProductionConnRefs(ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		logger.Warn("production conn ref heal: list projects failed", "err", err)
		return
	}
	for i := range projects {
		project := projects[i].Name
		ns, err := s.namespaceFor(ctx, project)
		if err != nil {
			logger.Warn("production conn ref heal: resolve namespace failed", "project", project, "err", err)
			continue
		}
		all, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
		if err != nil {
			logger.Warn("production conn ref heal: list addons failed", "project", project, "err", err)
			continue
		}
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
		if err != nil {
			logger.Warn("production conn ref heal: list envs failed", "project", project, "err", err)
			continue
		}
		for j := range envs {
			e := &envs[j]
			scope := e.Labels[labelEnv]
			if scope == "" || scope == "production" || addons.IsPreviewEnv(e) {
				continue
			}
			var withheld []string
			if _, withheld = addons.WithholdProductionConnRefs(e.Spec.EnvVars, nil, e.Spec.EnvFromSecrets, all, scope, false, addons.OwnsAddons(e.Annotations), nil); len(withheld) == 0 {
				continue
			}
			_, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, e.Name, func(cur *kube.KusoEnvironment) error {
				cur.Spec.EnvVars, withheld = addons.WithholdProductionConnRefs(cur.Spec.EnvVars, nil, cur.Spec.EnvFromSecrets, all, scope, false, addons.OwnsAddons(cur.Annotations), nil)
				return nil
			})
			if err != nil {
				logger.Warn("production conn ref heal: update env failed", "project", project, "env", e.Name, "err", err)
				continue
			}
			logger.Warn("production conn ref heal: dropped variables that read production addons from an isolated environment",
				"project", project, "env", e.Name, "dropped", withheld)
		}
	}
}
