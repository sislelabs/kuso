package http

import (
	"fmt"
	"net/http"
	"strings"

	"kuso/server/internal/kube"
)

type serviceRoute struct {
	prefix               []string
	projectAt, serviceAt int
}

// serviceRoutes are the routes whose path names a service of a project.
// Handlers and the domain packages key labels, Secrets and locks off the
// short name, so a CR name ("shop-web") from the CLI must be folded to "web"
// before routing: given raw, env-var writes landed in an unmounted
// "shop-shop-web-secrets" and service patches matched no env.
var serviceRoutes = []serviceRoute{
	{[]string{"api", "projects", "", "services"}, 2, 4},
	{[]string{"ws", "projects", "", "services"}, 2, 4},
	{[]string{"api", "projects", "", "staged"}, 2, 4},
	{[]string{"api", "hooks", "deploy"}, 3, 4},
}

func shortServiceNames(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, err := shortServicePath(r.URL.Path)
		if err != nil {
			http.Error(w, err.Error(), http.StatusNotFound)
			return
		}
		if path != r.URL.Path {
			r.URL.Path = path
			r.URL.RawPath = ""
		}
		next.ServeHTTP(w, r)
	})
}

// shortServicePath refuses a CR name whose short form is itself another
// service's CR name (service "shop-staging" next to "staging" in project
// "shop"): what runs after it reads names again, so access could be checked
// on one service and the other changed.
func shortServicePath(path string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for _, rt := range serviceRoutes {
		if len(parts) <= rt.serviceAt || !matchesPrefix(parts, rt.prefix) {
			continue
		}
		project, service := parts[rt.projectAt], parts[rt.serviceAt]
		if project == "" || service == "" {
			return path, nil
		}
		short := kube.ServiceShort(project, service)
		if short == service {
			return path, nil
		}
		if again := kube.ServiceShort(project, short); again != short {
			return "", fmt.Errorf("service %q not found: %q is the service %q in project %s", service, short, again, project)
		}
		parts[rt.serviceAt] = short
		return "/" + strings.Join(parts, "/"), nil
	}
	return path, nil
}

func matchesPrefix(parts, prefix []string) bool {
	for i, p := range prefix {
		if p != "" && parts[i] != p {
			return false
		}
	}
	return true
}
