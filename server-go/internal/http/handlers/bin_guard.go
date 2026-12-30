package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
	"kuso/server/internal/trash"
)

// BinGuard refuses changes to a project, service, environment or addon that is in the
// recycle bin: they are stopped there, and a change would start them, or
// be lost when the bin purges them. Deleting one again, and the bin's own
// routes, go through.
type BinGuard struct {
	Kube      *kube.Client
	Namespace string
	// Bin names the item to restore; without it the object itself is named.
	Bin *trash.Service
}

// restoreRef is what `kuso trash restore` takes to bring the object back:
// the bin item that holds it, which for an environment deleted with its
// service or its group is that service or group.
func (g *BinGuard) restoreRef(ctx context.Context, project, kind, name string, annos map[string]string) string {
	if g.Bin.Enabled() {
		if it, err := g.Bin.Get(ctx, project, annos[kube.AnnInBin]); err == nil {
			return it.Kind + "/" + it.Name
		}
	}
	return kind + "/" + name
}

// envNames collects every string a JSON body gives "env": a key given
// twice names two environments here, whichever of them the handler takes.
type envNames []string

func (n *envNames) UnmarshalJSON(raw []byte) error {
	var env string
	if json.Unmarshal(raw, &env) == nil && env != "" {
		*n = append(*n, env)
	}
	return nil
}

// namedEnvs are the envs a write to a service names outside the path:
// ?env=, and "env" in a JSON body. This only gives the common routes the
// hint that names the bin item; the writes themselves check the environment
// they resolve (kube.EnvWritable). The body is read whole (the router caps
// it), decoded as the handlers decode it (the first JSON value), and put back.
func namedEnvs(r *http.Request) []string {
	var out envNames
	if env := r.URL.Query().Get("env"); env != "" {
		out = append(out, env)
	}
	if r.Body == nil || r.Body == http.NoBody {
		return out
	}
	raw, err := io.ReadAll(r.Body)
	// A read that failed fails again for the handler, after what was read.
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), r.Body), r.Body}
	if err != nil {
		return out
	}
	body := struct {
		Env *envNames `json:"env"`
	}{&out}
	_ = json.NewDecoder(bytes.NewReader(raw)).Decode(&body)
	return out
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
			writeErr(w, http.StatusConflict, fmt.Sprintf("%s %s is in the recycle bin; restore it first: kuso trash restore %s %s",
				kind, name, project, g.restoreRef(ctx, project, kind, name, annos)))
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
		svc := chi.URLParam(r, "service")
		envs := []string{chi.URLParam(r, "env")}
		if envs[0] == "" && svc != "" {
			// secret set --env, build trigger --env and the like.
			envs = namedEnvs(r)
		}
		for _, env := range envs {
			if env == "" || ns == "" || deletes("/api/projects/{project}/envs/{env}") {
				continue
			}
			var e *kube.KusoEnvironment
			var err error
			if svc != "" {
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
