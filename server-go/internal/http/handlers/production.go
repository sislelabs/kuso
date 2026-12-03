package handlers

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
	"kuso/server/internal/trash"
)

// ProductionGate applies the production rule (auth/production.go) to the
// project's routes: it finds which environments a changing request of an
// editor acts on and opens the request when none is production. A route
// whose handler calls requireEnvScope itself (auth.EnvNamed), or that needs
// its body to tell (editorBodyRoutes), does so there. Every other route is
// refused.
type ProductionGate struct {
	Kube      *kube.Client
	Namespace string
	Secrets   *secrets.Service
	// Production is projects.Service.ProductionAddons.
	Production func(ctx context.Context, project string) (map[string]bool, error)
	// Bin resolves the recycle bin's items for its restore and purge.
	Bin *trash.Service
}

type envTargets = func(context.Context) ([]string, error)

// editorTargets are the routes an editor may call outside production, and
// what each acts on.
var editorTargets = func() map[string]func(g *ProductionGate, r *http.Request) envTargets {
	const (
		svc   = "/api/projects/{project}/services/{service}"
		env   = svc + "/envs/{env}"
		addon = "/api/projects/{project}/addons/{addon}"
	)
	out := map[string]func(g *ProductionGate, r *http.Request) envTargets{
		"DELETE " + svc + "/secrets/{key}":                                          (*ProductionGate).secretKey,
		"DELETE /api/projects/{project}/envs/{env}":                                 (*ProductionGate).envCR,
		"DELETE /api/projects/{project}/env-groups/{name}":                          (*ProductionGate).group,
		"PATCH /api/projects/{project}/env-groups/{name}/services/{service}/branch": (*ProductionGate).group,
		"POST /api/projects/{project}/trash/{id}/restore":                           (*ProductionGate).binItem,
		"DELETE /api/projects/{project}/trash/{id}":                                 (*ProductionGate).binItem,
	}
	for _, r := range []string{
		"DELETE " + svc, "POST " + svc + "/rename", "POST " + svc + "/stop", "POST " + svc + "/start",
		"DELETE " + svc + "/env-vars/{name}", "POST " + svc + "/env",
		"POST " + svc + "/domains", "DELETE " + svc + "/domains/{host}",
		"POST " + svc + "/deploy-hook", "DELETE " + svc + "/deploy-hook",
		"PUT " + svc + "/subscribed-addons", "PUT " + svc + "/shared-env-keys",
		"PUT " + svc + "/vulns/policy", "POST " + svc + "/vulns/ignores", "DELETE " + svc + "/vulns/ignores/{id}",
		"DELETE " + svc + "/crons/{name}", "POST " + svc + "/crons/{name}/sync",
	} {
		out[r] = (*ProductionGate).service
	}
	for _, r := range []string{
		"PUT " + env + "/domains", "POST " + env + "/domains", "DELETE " + env + "/domains/{host}",
		"DELETE " + env + "/env-vars/{name}", "DELETE " + env + "/image",
	} {
		out[r] = (*ProductionGate).serviceEnv
	}
	for _, r := range []string{
		"PATCH " + addon, "DELETE " + addon, "PUT " + addon + "/placement", "POST " + addon + "/restart",
		"POST " + addon + "/repair-password", "POST " + addon + "/backups/run", "POST " + addon + "/backups/restore",
		"POST " + addon + "/backups/drill", "PUT " + addon + "/pitr",
		"POST " + addon + "/vulns/ignores", "DELETE " + addon + "/vulns/ignores/{id}", "POST " + addon + "/vulns/update-image",
	} {
		out[r] = (*ProductionGate).addon
	}
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		out[m+" "+addon+"/webui"] = (*ProductionGate).addon
		out[m+" "+addon+"/webui/*"] = (*ProductionGate).addon
	}
	return out
}()

// editorBodyRoutes name their environment in the body or the query: the
// handler calls requireNonProduction.
var editorBodyRoutes = map[string]bool{
	"POST /api/projects/{project}/env-groups":                                          true,
	"POST /api/projects/{project}/services/{service}/envs":                             true,
	"POST /api/projects/{project}/services/{service}/volumes/{volume}/backups/run":     true,
	"POST /api/projects/{project}/services/{service}/volumes/{volume}/backups/restore": true,
}

// EditorMay says where a project editor may make the change "METHOD pattern"
// makes: "anywhere", "non-production" or "nowhere".
func EditorMay(route string) string {
	if _, ok := auth.ProductionRoutes()[route]; ok {
		return "anywhere"
	}
	if editorTargets[route] != nil || editorBodyRoutes[route] || auth.EnvRuleOf(route) == auth.EnvNamed {
		return "non-production"
	}
	return "nowhere"
}

func (g *ProductionGate) service(r *http.Request) envTargets {
	return serviceTargets(g.Kube, g.Namespace, chi.URLParam(r, "project"), chi.URLParam(r, "service"))
}

func (g *ProductionGate) serviceEnv(r *http.Request) envTargets {
	return serviceEnvTarget(g.Kube, g.Namespace, chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "env"))
}

func (g *ProductionGate) envCR(r *http.Request) envTargets {
	project := chi.URLParam(r, "project")
	return g.withAddons(project, envCRTarget(g.Kube, g.Namespace, project, chi.URLParam(r, "env")))
}

// group is an env-group by its label.
func (g *ProductionGate) group(r *http.Request) envTargets {
	project, name := chi.URLParam(r, "project"), chi.URLParam(r, "name")
	return g.withAddons(project, func(ctx context.Context) ([]string, error) {
		// Its environments may be gone already, or not there yet.
		labels, err := envLabelTarget(g.Kube, g.Namespace, project, name)(ctx)
		if err != nil && !errors.Is(err, kube.ErrEnvNotFound) {
			return nil, err
		}
		return append(labels, name), nil
	})
}

// withAddons is the targets of deleting an environment, which deletes its
// addons: production too, when it uses one of them.
func (g *ProductionGate) withAddons(project string, targets envTargets) envTargets {
	return func(ctx context.Context) ([]string, error) {
		labels, err := targets(ctx)
		if err != nil {
			return nil, err
		}
		if g.Production == nil {
			return nil, errors.New("can't tell what production uses")
		}
		uses, err := g.Production(ctx, project)
		if err != nil {
			return nil, err
		}
		list, err := g.Kube.ListKusoAddonsByLabels(ctx, projectNamespace(ctx, g.Kube, g.Namespace, project), map[string]string{kube.LabelProject: project})
		if err != nil {
			return nil, err
		}
		for i := range list {
			if uses[list[i].Name] && slices.Contains(labels, list[i].Labels[kube.LabelEnv]) {
				return append(labels, "production"), nil
			}
		}
		return labels, nil
	}
}

// binItem is what restoring or purging a recycle bin item acts on: what
// deleting its object did. A whole project is production's.
func (g *ProductionGate) binItem(r *http.Request) envTargets {
	project, ref := chi.URLParam(r, "project"), chi.URLParam(r, "id")
	return func(ctx context.Context) ([]string, error) {
		if g.Bin == nil {
			return nil, errors.New("no recycle bin")
		}
		it, err := lookupBinItem(ctx, g.Bin, project, ref)
		if err != nil {
			return nil, err
		}
		switch it.Kind {
		case trash.KindService:
			return serviceTargets(g.Kube, g.Namespace, project, it.Name)(ctx)
		case trash.KindEnvironment:
			return g.withAddons(project, envCRTarget(g.Kube, g.Namespace, project, it.Name))(ctx)
		case trash.KindAddon:
			return addonWriteTargets(g.Kube, g.Namespace, g.Production, project, it.Name)(ctx)
		case trash.KindEnvGroup:
			return []string{it.Name}, nil
		}
		return []string{"production"}, nil
	}
}

func (g *ProductionGate) secretKey(r *http.Request) envTargets {
	return func(ctx context.Context) ([]string, error) {
		if g.Secrets == nil {
			return nil, errors.New("no secrets service")
		}
		return g.Secrets.ScopeTargets(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), r.URL.Query().Get("env"), chi.URLParam(r, "key"))
	}
}

func (g *ProductionGate) addon(r *http.Request) envTargets {
	return addonWriteTargets(g.Kube, g.Namespace, g.Production, chi.URLParam(r, "project"), chi.URLParam(r, "addon"))
}

// addonWriteTargets is the environments a change to an addon reaches: what
// addonEnvTargets finds, and production when it uses the addon or the addon
// holds a copy restored from a backup.
func addonWriteTargets(k *kube.Client, homeNS string, production func(context.Context, string) (map[string]bool, error), project, addon string) envTargets {
	return func(ctx context.Context) ([]string, error) {
		labels, err := addonEnvTargets(k, homeNS, project, addon)(ctx)
		if err != nil {
			return nil, err
		}
		a, err := k.GetKusoAddon(ctx, projectNamespace(ctx, k, homeNS, project), addons.CRName(project, addon))
		if err != nil {
			return nil, err
		}
		if production == nil {
			return nil, errors.New("can't tell what production uses")
		}
		uses, err := production(ctx, project)
		if err != nil {
			return nil, err
		}
		if uses[a.Name] || a.Spec.RestoreFrom != nil {
			labels = append(labels, "production")
		}
		return labels, nil
	}
}

// Middleware must run after the route is matched and the claims are set.
func (g *ProductionGate) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.ClaimsFromContext(r.Context())
		project := chi.URLParam(r, "project")
		if project == "" || !claims.ProductionGated(project) {
			next.ServeHTTP(w, r)
			return
		}
		r = r.WithContext(g.withOtherEnvs(r.Context()))
		key := r.Method + " " + chi.RouteContext(r.Context()).RoutePattern()
		if strings.HasPrefix(chi.RouteContext(r.Context()).RoutePattern(), "/api/me/") || editorBodyRoutes[key] || auth.EnvRuleOf(key) == auth.EnvNamed {
			next.ServeHTTP(w, r)
			return
		}
		target, ok := editorTargets[key]
		if !ok {
			refuseProduction(r.Context(), w, project)
			return
		}
		if requireNonProduction(r.Context(), w, project, target(g, r)) {
			next.ServeHTTP(w, r)
		}
	})
}

// requireNonProduction is the production rule for a request that acts on
// targets. It answers and returns false when an editor's request reaches
// production; no-op for callers the rule doesn't hold.
func requireNonProduction(ctx context.Context, w http.ResponseWriter, project string, targets envTargets) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	if !claims.ProductionGated(project) {
		return true
	}
	labels, err := targets(ctx)
	if err != nil {
		claims.OpenNonProduction(project)
		if targetNotFound(err) {
			writeErr(w, http.StatusNotFound, "not found")
			return false
		}
		refuseProduction(ctx, w, project)
		return false
	}
	if !claims.OpenNonProduction(project, labels...) {
		refuseProduction(ctx, w, project)
		return false
	}
	return true
}

func targetNotFound(err error) bool {
	return errors.Is(err, kube.ErrEnvNotFound) || errors.Is(err, kube.ErrNotOwned) || errors.Is(err, crons.ErrNotFound) ||
		errors.Is(err, secrets.ErrNotFound) || errors.Is(err, trash.ErrNotFound) || apierrors.IsNotFound(err)
}

// ProductionAccessCode is the error code of a 403 from the production rule.
const ProductionAccessCode = "production_admin_required"

func refuseProduction(ctx context.Context, w http.ResponseWriter, project string) {
	err := auth.ProductionRefusal(project, insteadOf(ctx, project))
	if readsData(ctx) {
		err = auth.ProductionReadRefusal(project, insteadOf(ctx, project))
	}
	writeErrCode(w, http.StatusForbidden, "forbidden: "+err.Error(), ProductionAccessCode)
}

// readsData: the request reads what production stores, and changes nothing.
func readsData(ctx context.Context) bool {
	rc := chi.RouteContext(ctx)
	if rc == nil {
		return false
	}
	p := rc.RoutePattern()
	return strings.Contains(p, "/sql/") && (rc.RouteMethod == http.MethodGet || strings.HasSuffix(p, "/sql/query"))
}

// insteadOf is the command that makes the request's change in another
// environment: one the project has, else staging after creating it.
func insteadOf(ctx context.Context, project string) string {
	rc := chi.RouteContext(ctx)
	if rc == nil {
		return "kuso environment create " + project + " staging"
	}
	other, create := "staging", "kuso environment create "+project+" staging, then "
	if names := otherEnvNames(ctx, project); len(names) > 0 {
		other, create = names[0], ""
		if slices.Contains(names, "staging") {
			other = "staging"
		}
	}
	p, service := rc.RoutePattern(), rc.URLParam("service")
	on := func(cmd, rest string) string {
		return create + strings.TrimSpace("kuso "+cmd+" "+project+" "+service+" "+rest)
	}
	switch {
	case strings.Contains(p, "/sql/"):
		return "kuso db sql " + project + ` ADDON "SELECT …" on an addon of another environment (kuso get addons ` + project + ")"
	case service == "":
	case p == "/api/projects/{project}/services/{service}":
		// Settings are the service's, so its environments share them; an env
		// group's copy is a service of its own.
		if create == "" {
			return "change it in " + other + ": kuso service set " + project + " " + service + " --env " + other
		}
		return "kuso environment create " + project + " staging, then change it there: kuso service set " + project + " " + service + " --env staging"
	case strings.Contains(p, "/secrets"):
		return on("secret set", "KEY --env "+other)
	case strings.Contains(p, "/env-vars"), strings.HasSuffix(p, "/env"), strings.HasSuffix(p, "/changes"):
		return on("env set", "KEY=VALUE --env "+other)
	case strings.Contains(p, "/domains"):
		return on("environment domain add", other+" HOST")
	case strings.HasSuffix(p, "/image"):
		return on("deploy image", "--env "+other+" --tag TAG")
	case strings.HasSuffix(p, "/password"):
		return on("environment protect", "--env "+other)
	case strings.HasSuffix(p, "/ip-allowlist"):
		return on("environment allow-ips", "--env "+other+" RANGE")
	case strings.HasSuffix(p, "/maintenance"):
		return on("environment maintenance on", "--env "+other)
	}
	return "kuso environment create " + project + " staging"
}

type otherEnvsKey struct{}

// withOtherEnvs lets a refusal further down name the project's other
// environments. Previews come and go with their pull request, so they
// aren't offered.
func (g *ProductionGate) withOtherEnvs(ctx context.Context) context.Context {
	return context.WithValue(ctx, otherEnvsKey{}, func(ctx context.Context, project string) []string {
		envs, err := projectEnvs(ctx, g.Kube, g.Namespace, project)
		if err != nil {
			return nil
		}
		var out []string
		for i := range envs {
			l := envs[i].Labels[kube.LabelEnv]
			if l != "" && l != "production" && !strings.HasPrefix(l, "preview-") && !slices.Contains(out, l) {
				out = append(out, l)
			}
		}
		slices.Sort(out)
		return out
	})
}

// otherEnvNames is the project's environments besides production and its
// previews, sorted; nil when unknown.
func otherEnvNames(ctx context.Context, project string) []string {
	if fn, ok := ctx.Value(otherEnvsKey{}).(func(context.Context, string) []string); ok {
		return fn(ctx, project)
	}
	return nil
}

// requireNewEnv is the production rule for creating environment name. An
// editor's has its own data: one that shares production's could change it.
func requireNewEnv(ctx context.Context, w http.ResponseWriter, project, name string, sharesAddons bool) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	if sharesAddons && claims.ProductionGated(project) {
		writeErrCode(w, http.StatusForbidden, "forbidden: sharing production's addons with a new environment lets it change production's data, which needs the project admin role; give "+name+" its own addons instead", ProductionAccessCode)
		return false
	}
	return requireNonProduction(ctx, w, project, func(context.Context) ([]string, error) { return []string{name}, nil })
}

// requireOwnAddons refuses an editor who subscribes an environment's service
// to addons that belong to production: by label, by production mounting it,
// or by holding a restore of production's data (addonWriteTargets).
func (h *ProjectsHandler) requireOwnAddons(ctx context.Context, w http.ResponseWriter, project, service string, names []string) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	if !claims.ProductionGated(project) {
		return true
	}
	cur, err := h.Svc.GetService(ctx, project, service)
	if err != nil {
		h.fail(w, "set subscribed addons", err)
		return false
	}
	envs, err := projectEnvs(ctx, h.Kube, h.Namespace, project)
	if err != nil {
		h.fail(w, "set subscribed addons", err)
		return false
	}
	// The subscription gains nothing when every non-production env of the
	// service mounts the conn already. Production's own mount doesn't count:
	// it always has production's addons.
	mounted := func(n string) bool {
		conn, some := addons.CRName(project, n)+"-conn", false
		for i := range envs {
			e := &envs[i]
			if e.Spec.Service != cur.Name || kube.IsProductionEnv(e) {
				continue
			}
			if !slices.Contains(e.Spec.EnvFromSecrets, conn) {
				return false
			}
			some = true
		}
		return some
	}
	for _, n := range names {
		if slices.Contains(cur.Spec.SubscribedAddons, n) || mounted(n) {
			continue
		}
		if !requireNonProduction(ctx, w, project, addonWriteTargets(h.Kube, h.Namespace, h.Svc.ProductionAddons, project, n)) {
			return false
		}
	}
	return true
}

// requireFreeHost refuses an editor's environment a host of its own that a
// wildcard of production serves now.
func (h *ProjectsHandler) requireFreeHost(ctx context.Context, w http.ResponseWriter, project, host string) bool {
	claims, _ := auth.ClaimsFromContext(ctx)
	if host == "" || !claims.ProductionGated(project) {
		return true
	}
	envs, err := projectEnvs(ctx, h.Kube, h.Namespace, project)
	if err != nil {
		h.fail(w, "add environment", err)
		return false
	}
	for i := range envs {
		l := envs[i].Labels[kube.LabelEnv]
		if (l == "" || l == "production") && slices.ContainsFunc(envs[i].Spec.WildcardDomains, func(d kube.KusoWildcardDomain) bool {
			return projects.WildcardCovers(strings.ToLower(d.Host), strings.ToLower(strings.TrimSpace(host)))
		}) {
			refuseProduction(ctx, w, project)
			return false
		}
	}
	return true
}
