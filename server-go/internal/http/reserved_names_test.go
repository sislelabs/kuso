package http

import (
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/projects"
)

// chi serves a static segment before a parameter, so a project (or service)
// named like a static segment mounted beside {project} (or {service}) has
// that route of its own shadowed. Every such segment has to be a name create
// and rename refuse.
func TestStaticRouteSegmentsAreReservedNames(t *testing.T) {
	r, _ := fullRouter(t)
	routes := walkRoutes(t, r)
	checks := map[string]func(string) error{
		"{project}": projects.CheckReservedProjectName,
		"{service}": projects.CheckServiceName,
	}
	// The parents that have a parameter child, by parameter.
	parents := map[string]string{}
	for _, rt := range routes {
		segs := strings.Split(rt.pattern, "/")
		for i, seg := range segs {
			if checks[seg] != nil {
				parents[strings.Join(segs[:i], "/")] = seg
			}
		}
	}
	if parents["/api/projects"] != "{project}" || parents["/api/projects/{project}/services"] != "{service}" {
		t.Fatalf("the router no longer has the routes this test reads: %v", parents)
	}
	seen := map[string]bool{}
	for _, rt := range routes {
		segs := strings.Split(rt.pattern, "/")
		for i, seg := range segs {
			param := parents[strings.Join(segs[:i], "/")]
			if param == "" || strings.HasPrefix(seg, "{") || seg == "*" || seen[param+seg] {
				continue
			}
			seen[param+seg] = true
			if checks[param](seg) == nil {
				t.Errorf("%s: %q can be the name of a %s, whose own routes this one then shadows; reserve the name (projects.reservedAPIProjectNames or CheckServiceName)",
					rt, seg, strings.Trim(param, "{}"))
			}
		}
	}
	if !seen["{project}pulse"] {
		t.Fatal("GET /api/projects/pulse was not looked at")
	}
}

// A project made before its name was reserved can still be deleted, and
// everything below it is still served: only its own GET is shadowed.
func TestProjectWithReservedNameIsStillDeletable(t *testing.T) {
	r, _ := fullRouter(t)
	for _, tc := range []struct{ method, path, want string }{
		{"DELETE", "/api/projects/pulse", "/api/projects/{project}"},
		{"PATCH", "/api/projects/summary", "/api/projects/{project}"},
		{"GET", "/api/projects/pulse/services", "/api/projects/{project}/services"},
		{"DELETE", "/api/projects/import/services/web", "/api/projects/{project}/services/{service}"},
	} {
		rctx := chi.NewRouteContext()
		if !r.Match(rctx, tc.method, tc.path) || rctx.RoutePattern() != tc.want {
			t.Errorf("%s %s is served by %q, want %q", tc.method, tc.path, rctx.RoutePattern(), tc.want)
		}
	}
}
