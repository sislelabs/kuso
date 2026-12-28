package handlers

import (
	"cmp"
	"context"
	"strings"

	"kuso/server/internal/kube"
)

// envGroupTarget redirects (service, env) to the env-group clone that
// actually carries env: `web --env staging` is served by KusoService
// web-staging, whose env CR is web-staging-production. It returns the
// inputs unchanged unless the resolver lands on a different service, so
// every non-group request keeps its existing lookup and error shape.
func envGroupTarget(ctx context.Context, k *kube.Client, homeNS, project, service, env string) (string, string) {
	if k == nil || env == "" || strings.HasPrefix(env, "build:") || strings.HasPrefix(env, "run:") {
		return service, env
	}
	ns := homeNS
	proj, err := k.GetKusoProject(ctx, homeNS, project)
	if err != nil {
		return service, env
	}
	if proj.Spec.Namespace != "" {
		ns = proj.Spec.Namespace
	}
	return k.ServiceEnvTarget(ctx, ns, project, service, env)
}

// shownAs is the short service and env name to record for what
// service+env address, as kube.EnvShownAs has them. It returns its input
// when there is no such env, with "" read as production.
func shownAs(ctx context.Context, k *kube.Client, homeNS, project, service, env string) (string, string) {
	env = cmp.Or(env, "production")
	if k == nil {
		return service, env
	}
	e, err := k.ResolveServiceEnv(ctx, projectNamespace(ctx, k, homeNS, project), project, service, env)
	if err != nil {
		return service, env
	}
	return kube.EnvShownAs(project, e)
}
