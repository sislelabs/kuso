package projects

import (
	"context"
	"log/slog"

	"kuso/server/internal/kube"
)

func needsIngressAuthMarker(e *kube.KusoEnvironment) bool {
	return (e.Spec.BasicAuthSecret != "" || e.Spec.IPAllowList != nil) && e.Spec.BasicAuthMarker == ""
}

// HealIngressAuthMarkers gives password-protected envs from before markers
// (previews behind previews.basicAuthSecret) one. The activator refuses
// them until they have it. Idempotent.
func (s *Service) HealIngressAuthMarkers(ctx context.Context, logger *slog.Logger) {
	projects, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		logger.Warn("ingress-auth heal: list projects failed", "err", err)
		return
	}
	healed := 0
	for i := range projects {
		project := projects[i].Name
		ns, err := s.namespaceFor(ctx, project)
		if err != nil {
			logger.Warn("ingress-auth heal: resolve namespace failed", "project", project, "err", err)
			continue
		}
		envs, err := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project})
		if err != nil {
			logger.Warn("ingress-auth heal: list envs failed", "project", project, "err", err)
			continue
		}
		for j := range envs {
			if !needsIngressAuthMarker(&envs[j]) {
				continue
			}
			marker, err := kube.NewIngressAuthMarker()
			if err != nil {
				logger.Warn("ingress-auth heal: marker failed", "err", err)
				return
			}
			if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, ns, envs[j].Name, func(env *kube.KusoEnvironment) error {
				if needsIngressAuthMarker(env) {
					env.Spec.BasicAuthMarker = marker
				}
				return nil
			}); err != nil {
				logger.Warn("ingress-auth heal: update env failed", "env", envs[j].Name, "err", err)
				continue
			}
			healed++
		}
	}
	if healed > 0 {
		logger.Info("ingress-auth heal: stamped envs", "count", healed)
	}
}
