package handlers

import (
	"context"
	"net/http"
	"slices"

	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
)

// cronTarget is the targets func of a request about one cron: the env it
// runs as, and production too when it mounts a Secret a production env
// mounts (production's database, say). A cron from before envScope has no
// env and counts as production's.
func (h *CronsHandler) cronTarget(r *http.Request) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		c, err := h.cronForRuns(ctx, r)
		if err != nil {
			return nil, err
		}
		suggestInstead(ctx, envFlagInstead(h.Svc.Kube, h.Svc.Namespace, c.Spec.Project))
		labels := []string{c.Spec.EnvScope}
		envs, err := projectEnvs(ctx, h.Svc.Kube, h.Svc.Namespace, c.Spec.Project)
		if err != nil {
			return nil, err
		}
		for i := range envs {
			if envs[i].Labels[kube.LabelEnv] != "production" {
				continue
			}
			if slices.ContainsFunc(c.Spec.EnvFromSecrets, func(s string) bool { return slices.Contains(envs[i].Spec.EnvFromSecrets, s) }) {
				labels = append(labels, "production")
				break
			}
		}
		return labels, nil
	}
}

// envVisibleCrons drops the crons of environments a caller limited to
// environments doesn't reach.
func envVisibleCrons(ctx context.Context, project string, in []kube.KusoCron) []kube.KusoCron {
	claims, _ := auth.ClaimsFromContext(ctx)
	if !claims.EnvConfined(project) {
		return in
	}
	return slices.DeleteFunc(slices.Clone(in), func(c kube.KusoCron) bool {
		return !claims.SeesEnvironment(project, c.Spec.EnvScope)
	})
}
