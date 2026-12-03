package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/runs"
)

// requireEnvScope checks a request against a caller limited to environments
// of project, by token or by grant. targets returns the env label of
// everything the request would act on, found the same way the handler finds
// it. Call it before requireProjectAccess, which refuses such a caller
// until it has passed. No-op for every other caller.
func requireEnvScope(ctx context.Context, w http.ResponseWriter, project string, targets func(context.Context) ([]string, error)) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return true
	}
	if !claims.EnvLimited(project) {
		return requireNonProduction(ctx, w, project, targets)
	}
	if err := checkEnvScope(ctx, claims, project, targets); err != nil {
		hint := ""
		if rc := chi.RouteContext(ctx); rc != nil {
			hint = claims.ProposeHint(rc.RouteMethod, project)
		}
		writeErr(w, http.StatusForbidden, "forbidden: "+err.Error()+hint)
		return false
	}
	return true
}

// checkEnvScope is requireEnvScope for callers that hold claims but no
// request context (WebSockets). A target that can't be resolved is refused
// like one out of scope, so the answer says nothing about what exists.
func checkEnvScope(ctx context.Context, claims *auth.Claims, project string, targets func(context.Context) ([]string, error)) error {
	if !claims.EnvLimited(project) {
		return nil
	}
	labels, err := targets(ctx)
	if err != nil {
		labels = nil
	}
	if claims.ProductionGated(project) {
		claims.OpenNonProduction(project, labels...)
	}
	if claims.GrantEnvironments(project, labels...) || claims.EnvFallback(project) {
		return nil
	}
	return envScopeErr(claims, project)
}

func envScopeErr(claims *auth.Claims, project string) error {
	why := auth.ErrEnvAccess
	if claims.Scope.EnvLimited() {
		why = auth.ErrScope
	}
	return fmt.Errorf("%w: %s; name one of those environments, and nothing production uses may be affected", why, claims.EnvLimitString(project))
}

// envConfined reports whether the caller acts on project only through the
// environments it is limited to.
func envConfined(ctx context.Context, project string) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	return claims.EnvConfined(project)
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

// serviceTargets is the targets func of a request that acts on a whole
// service: the env of every copy of it. Covered only for a service that runs
// nowhere else, such as an env group's clone.
func serviceTargets(k *kube.Client, homeNS, project, service string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if k == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, k, homeNS, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		svc, err := k.GetOwnedService(ctx, ns, project, kube.ServiceFQN(project, kube.ServiceShort(project, service)))
		if err != nil {
			return nil, err
		}
		label := svc.Labels[kube.LabelEnv]
		if label == "" {
			label = "production"
		}
		out := []string{label}
		envs, err := k.ListKusoEnvironmentsLive(ctx, ns, map[string]string{kube.LabelProject: project})
		if err != nil {
			return nil, err
		}
		for i := range envs {
			if envs[i].Spec.Service == svc.Name {
				out = append(out, envs[i].Labels[kube.LabelEnv])
			}
		}
		// Its image and variables reach the services built from it.
		svcs, err := k.ListProjectServices(ctx, ns, project)
		if err != nil {
			return nil, err
		}
		for i := range svcs {
			if svcs[i].Spec.Project == project && svcs[i].Spec.FromService == kube.ServiceShort(project, svc.Name) {
				from := svcs[i].Labels[kube.LabelEnv]
				if from == "" {
					from = "production"
				}
				out = append(out, from)
			}
		}
		return out, nil
	}
}

// revisionTargets is what a revision of kind/name is about.
func revisionTargets(k *kube.Client, homeNS, project, kind, name string) func(context.Context) ([]string, error) {
	switch kind {
	case "service":
		return serviceTargets(k, homeNS, project, name)
	case "environment":
		return envCRTarget(k, homeNS, project, project+"-"+name)
	}
	return func(context.Context) ([]string, error) { return nil, errors.New("not one environment's") }
}

// mayExec: the caller may change what code runs with the service's secrets.
// Never for one who acts through a limit to environments.
func mayExec(ctx context.Context, dbConn *db.DB, project string) bool {
	return !envConfined(ctx, project) && callerCanReadSecrets(ctx, dbConn, project)
}

// refuseConfinedValue refuses a value that could name another environment's
// Secret, or read this one's.
func refuseConfinedValue(ctx context.Context, w http.ResponseWriter, project, value string, ref bool) bool {
	if !envConfined(ctx, project) || (!ref && !strings.Contains(value, "${{") && !projects.HasEnvExpansion(value)) {
		return false
	}
	writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can set plain values only, not references")
	return true
}

// refuseConfinedPatch refuses the settings that reach beyond the service's
// own pods.
func refuseConfinedPatch(ctx context.Context, w http.ResponseWriter, project string, req *projects.PatchServiceRequest) bool {
	if req == nil || !envConfined(ctx, project) {
		return false
	}
	if f := projects.ConfinedPatchRefused(*req); len(f) > 0 {
		writeErr(w, http.StatusForbidden, "forbidden: access limited to environments can't change "+strings.Join(f, ", "))
		return true
	}
	return false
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

// scopedEnv resolves the env an env-limited caller names and grants it, so
// the handler acts on exactly the env that was checked. e is nil for every
// other caller: the handler keeps its own lookup.
func scopedEnv(ctx context.Context, w http.ResponseWriter, k *kube.Client, homeNS, project, service, env string) (e *kube.KusoEnvironment, ok bool) {
	ok = requireEnvScope(ctx, w, project, envTarget(func(ctx context.Context) (*kube.KusoEnvironment, error) {
		if k == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, k, homeNS, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		var err error
		e, err = k.ResolveServiceEnv(ctx, ns, project, service, env)
		return e, err
	}))
	if !envConfined(ctx, project) {
		e = nil
	}
	return e, ok
}

// storedEnvFilter limits a read of stored rows (logs, errors, requests),
// which are keyed by env label, to what an env-limited caller may see. The
// returned service and env replace the caller's: the filter is the checked
// env's label, whatever form the caller named it in. Other callers get their
// own values back. An empty service reads the whole project's rows for env.
func storedEnvFilter(ctx context.Context, w http.ResponseWriter, k *kube.Client, homeNS, project, service, env string) (svc, label string, ok bool) {
	claims, _ := auth.ClaimsFromContext(ctx)
	if !claims.EnvLimited(project) {
		if service != "" {
			// Rows of an env-group copy are under the copy's name.
			service, _ = envGroupTarget(ctx, k, homeNS, project, service, env)
		}
		return service, env, true
	}
	if service != "" {
		e, ok := scopedEnv(ctx, w, k, homeNS, project, service, env)
		if !ok {
			return "", "", false
		}
		if e == nil {
			return service, env, true
		}
		return kube.ServiceShort(project, e.Spec.Service), e.Labels[kube.LabelEnv], true
	}
	label = env
	if n, ok := strings.CutPrefix(env, "pr-"); ok {
		label = "preview-pr-" + n
	}
	if !requireEnvScope(ctx, w, project, envLabelTarget(k, homeNS, project, label)) {
		return "", "", false
	}
	if !envConfined(ctx, project) {
		label = env
	}
	return "", label, true
}

// envLabelTarget is the targets func of a request that acts on every env
// of the project labelled label; at least one must be live. Rows some pods
// wrote carry an env's CR name where the label belongs, so a label equal to
// the name of an env out of scope is refused too.
func envLabelTarget(k *kube.Client, homeNS, project, label string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		envs, err := projectEnvs(ctx, k, homeNS, project)
		if err != nil {
			return nil, err
		}
		var labels []string
		live := false
		for i := range envs {
			l := envs[i].Labels[kube.LabelEnv]
			live = live || l == label
			if l == label || envs[i].Name == label {
				labels = append(labels, l)
			}
		}
		if !live {
			return nil, kube.ErrEnvNotFound
		}
		return labels, nil
	}
}

func projectEnvs(ctx context.Context, k *kube.Client, homeNS, project string) ([]kube.KusoEnvironment, error) {
	if k == nil {
		return nil, errors.New("no kube client")
	}
	ns := projectNamespace(ctx, k, homeNS, project)
	if ns == "" {
		return nil, errors.New("project namespace unknown")
	}
	envs, err := k.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{kube.LabelProject: project})
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(envs, func(e kube.KusoEnvironment) bool { return e.Spec.Project != project }), nil
}

// addonEnvTargets is the targets func of a read of one addon's contents:
// the env that owns the addon, and every env and cron of the project that
// holds one of its credentials. An addon no env owns, an external one and a
// database on the shared instance server are never one environment's alone.
func addonEnvTargets(k *kube.Client, homeNS, project, addon string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		if k == nil {
			return nil, errors.New("no kube client")
		}
		ns := projectNamespace(ctx, k, homeNS, project)
		if ns == "" {
			return nil, errors.New("project namespace unknown")
		}
		a, err := k.GetKusoAddon(ctx, ns, addons.CRName(project, addon))
		if err != nil {
			return nil, err
		}
		if a.Spec.Project != project {
			return nil, kube.ErrNotOwned
		}
		if isExternalAddon(a) || isInstanceAddon(a) {
			return nil, errors.New("the addon is not one environment's")
		}
		labels := []string{a.Labels[kube.LabelEnv]}
		envs, err := projectEnvs(ctx, k, homeNS, project)
		if err != nil {
			return nil, err
		}
		for i := range envs {
			if holdsAddonSecret(a.Name, envs[i].Spec.EnvFromSecrets, envs[i].Spec.EnvVars) {
				labels = append(labels, envs[i].Labels[kube.LabelEnv])
			}
		}
		crons, err := k.ListProjectCrons(ctx, ns, project)
		if err != nil {
			return nil, err
		}
		for i := range crons {
			if crons[i].Spec.Project == project && holdsAddonSecret(a.Name, crons[i].Spec.EnvFromSecrets, cronEnvVars(&crons[i])) {
				labels = append(labels, crons[i].Spec.EnvScope)
			}
		}
		return labels, nil
	}
}

func cronEnvVars(c *kube.KusoCron) []kube.KusoEnvVar {
	out := make([]kube.KusoEnvVar, len(c.Spec.Env))
	for i, v := range c.Spec.Env {
		out[i] = kube.KusoEnvVar{Name: v.Name, Value: v.Value, ValueFrom: v.ValueFrom}
	}
	return out
}

// holdsAddonSecret reports whether an env mounts or references any Secret
// of the addon (-conn, -readonly, -root, -admin).
func holdsAddonSecret(addonCR string, envFrom []string, vars []kube.KusoEnvVar) bool {
	of := func(secret string) bool {
		for _, suffix := range []string{"-conn", "-readonly", "-root", "-admin"} {
			if secret == addonCR+suffix {
				return true
			}
		}
		return false
	}
	if slices.ContainsFunc(envFrom, of) {
		return true
	}
	return slices.ContainsFunc(vars, func(v kube.KusoEnvVar) bool {
		ref, _ := v.ValueFrom["secretKeyRef"].(map[string]any)
		name, _ := ref["name"].(string)
		return of(name)
	})
}
