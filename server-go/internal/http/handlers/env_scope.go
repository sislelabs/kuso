package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/runs"
)

// requireEnvScope checks a request against a token limited to environments.
// targets returns the env label of everything the request would act on,
// found the same way the handler finds it. Call it before
// requireProjectAccess, which refuses such a token until it has passed.
// No-op for every other caller.
func requireEnvScope(ctx context.Context, w http.ResponseWriter, targets func(context.Context) ([]string, error)) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return true
	}
	if err := checkEnvScope(ctx, claims, targets); err != nil {
		writeErr(w, http.StatusForbidden, "forbidden: "+err.Error())
		return false
	}
	return true
}

// checkEnvScope is requireEnvScope for callers that hold claims but no
// request context (WebSockets). A target that can't be resolved is refused
// like one out of scope, so the answer says nothing about what exists.
func checkEnvScope(ctx context.Context, claims *auth.Claims, targets func(context.Context) ([]string, error)) error {
	if !claims.EnvLimited() {
		return nil
	}
	labels, err := targets(ctx)
	if err == nil && claims.GrantEnvironments(labels...) {
		return nil
	}
	return fmt.Errorf("%w: the token has %s; name one of those environments, and nothing production uses may be affected", auth.ErrScope, claims.Scope)
}

// envLimited reports whether the caller's token is limited to environments.
func envLimited(ctx context.Context) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	return claims.EnvLimited()
}

// envTarget is the targets func of a request that acts on one env.
func envTarget(resolve func(context.Context) (*kube.KusoEnvironment, error)) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		e, err := resolve(ctx)
		if err != nil {
			return nil, err
		}
		return []string{e.Labels[kube.LabelEnv]}, nil
	}
}

// serviceEnvTarget resolves (service, env) with kube.ResolveServiceEnv.
func serviceEnvTarget(k *kube.Client, homeNS, project, service, env string) func(context.Context) ([]string, error) {
	return envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		if k == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, k, homeNS, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		return k.ResolveServiceEnv(ctx, ns, project, service, env)
	})
}

// envCRTarget reads the project's env CR named name.
func envCRTarget(k *kube.Client, homeNS, project, name string) func(context.Context) ([]string, error) {
	return envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		if k == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, k, homeNS, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		return k.GetOwnedEnv(ctx, ns, project, "", name)
	})
}

// logTargets covers the forms ?env= takes on the log routes: an env, or
// build:<name> / run:<name>.
func logTargets(k *kube.Client, homeNS string, b *builds.Service, rs *runs.Service, project, service, env string) func(context.Context) ([]string, error) {
	if name, ok := strings.CutPrefix(env, "build:"); ok {
		return func(ctx context.Context) ([]string, error) {
			if b == nil {
				return nil, errors.New("no build service")
			}
			return b.BuildTargets(ctx, project, strings.TrimPrefix(service, project+"-"), name, false)
		}
	}
	if name, ok := strings.CutPrefix(env, "run:"); ok {
		return envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
			if rs == nil {
				return nil, errors.New("no run service")
			}
			return rs.RunEnv(ctx, project, name)
		})
	}
	return serviceEnvTarget(k, homeNS, project, service, env)
}
