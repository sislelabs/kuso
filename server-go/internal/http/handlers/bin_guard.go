package handlers

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

// BinGuard refuses changes to a project, service, environment or addon that is in the
// recycle bin: they are stopped there, and a change would start them, or
// be lost when the bin purges them. Deleting one again, and the bin's own
// routes, go through.
type BinGuard struct {
	Kube      *kube.Client
	Namespace string
}

// Middleware must run after the route is matched.
func (g *BinGuard) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := chi.URLParam(r, "project")
		rc := chi.RouteContext(r.Context())
		if g.Kube == nil || project == "" || rc == nil || r.Method == http.MethodGet || r.Method == http.MethodHead ||
			strings.HasPrefix(rc.RoutePattern(), "/api/projects/{project}/trash") {
			next.ServeHTTP(w, r)
			return
		}
		pattern := rc.RoutePattern()
		deletes := func(p string) bool { return r.Method == http.MethodDelete && pattern == p }
		ctx := r.Context()
		in := func(kind, name string, annos map[string]string, err error) bool {
			if err != nil || !kube.InBin(annos) {
				return false
			}
			writeErr(w, http.StatusConflict, fmt.Sprintf("%s %s is in the recycle bin; restore it first: kuso trash restore %s %s/%s", kind, name, project, kind, name))
			return true
		}
		if !deletes("/api/projects/{project}") {
			p, err := g.Kube.GetKusoProject(ctx, g.Namespace, project)
			if in("project", project, annotationsOf(p), err) {
				return
			}
		}
		ns := projectNamespace(ctx, g.Kube, g.Namespace, project)
		if svc := chi.URLParam(r, "service"); svc != "" && ns != "" && !deletes("/api/projects/{project}/services/{service}") {
			s, err := g.Kube.GetKusoService(ctx, ns, kube.ServiceFQN(project, svc))
			if in("service", svc, annotationsOf(s), err) {
				return
			}
		}
		if a := chi.URLParam(r, "addon"); a != "" && ns != "" && !deletes("/api/projects/{project}/addons/{addon}") {
			cr, err := g.Kube.GetKusoAddon(ctx, ns, addons.CRName(project, a))
			if in("addon", a, annotationsOf(cr), err) {
				return
			}
		}
		if env := chi.URLParam(r, "env"); env != "" && ns != "" && !deletes("/api/projects/{project}/envs/{env}") {
			var e *kube.KusoEnvironment
			var err error
			if svc := chi.URLParam(r, "service"); svc != "" {
				e, err = g.Kube.ResolveServiceEnv(ctx, ns, project, svc, env)
			} else {
				e, err = g.Kube.GetOwnedEnv(ctx, ns, project, "", env)
			}
			if in("environment", env, annotationsOf(e), err) {
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func annotationsOf[T any, P interface {
	*T
	GetAnnotations() map[string]string
}](o P) map[string]string {
	if o == nil {
		return nil
	}
	return o.GetAnnotations()
}
