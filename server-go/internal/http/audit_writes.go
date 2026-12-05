package http

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	httphandlers "kuso/server/internal/http/handlers"
)

// auditWrites gives every change a signed-in caller makes an audit row: one
// whose handler wrote none of its own gets a row naming the route, so a new
// handler can't leave a change out of the trail. Values stay out of it, so
// the query string does too.
func auditWrites(a *audit.Service) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if a == nil || !mutates(r) || personal(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, logged := audit.MarkRequest(r.Context())
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			next.ServeHTTP(sw, r.WithContext(ctx))
			if sw.code >= http.StatusMultipleChoices || logged() {
				return
			}
			var user, pattern string
			if c, ok := auth.ClaimsFromContext(ctx); ok && c != nil {
				user = c.UserID
			}
			if rc := chi.RouteContext(ctx); rc != nil {
				pattern = rc.RoutePattern()
			}
			if q := oaDryRun[r.Method+" "+pattern]; q != "" && strings.Contains("&"+r.URL.RawQuery+"&", "&"+q+"&") {
				return // a preview changed nothing
			}
			if probes[r.Method+" "+pattern] {
				return
			}
			action, msg := routeAudit(chi.RouteContext(ctx), r.Method+" "+pattern, r.URL.Path)
			a.Log(ctx, audit.Entry{
				User:     user,
				Severity: "info",
				Action:   action,
				Pipeline: chi.URLParam(r, "project"),
				App:      chi.URLParam(r, "service"),
				Phase:    chi.URLParam(r, "env"),
				Resource: "api",
				Message:  msg,
			})
		})
	}
}

// routeActions type the changes whose handlers write no row of their own,
// so the trail titles them as changes ("service.update"), not as route
// templates. A route missing here still gets a row, named by its route.
var routeActions = func() map[string]string {
	const (
		p     = "/api/projects/{project}"
		svc   = p + "/services/{service}"
		env   = svc + "/envs/{env}"
		addon = p + "/addons/{addon}"
	)
	return map[string]string{
		"PATCH " + p:                                    "project.update",
		"POST " + p + "/env-isolation/stamp":            "project.env_isolation",
		"PUT " + p + "/staged/{service}":                "staged.set",
		"DELETE " + p + "/staged/{service}":             "staged.delete",
		"DELETE " + p + "/staged":                       "staged.delete",
		"PATCH " + svc:                                  "service.update",
		"PUT " + svc + "/env-vars/{name}":               "service.env.set",
		"DELETE " + svc + "/env-vars/{name}":            "service.env.unset",
		"POST " + svc + "/domains":                      "domain.add",
		"DELETE " + svc + "/domains/{host}":             "domain.remove",
		"POST " + env + "/domains":                      "domain.add",
		"PUT " + env + "/domains":                       "domain.set",
		"DELETE " + env + "/domains/{host}":             "domain.remove",
		"PUT " + svc + "/subscribed-addons":             "service.addons.set",
		"PUT " + svc + "/shared-env-keys":               "service.shared_vars.set",
		"POST " + p + "/crons":                          "cron.create",
		"PATCH " + p + "/crons/{name}":                  "cron.update",
		"POST " + svc + "/crons":                        "cron.create",
		"PATCH " + svc + "/crons/{name}":                "cron.update",
		"POST " + svc + "/crons/{name}/sync":            "cron.sync",
		"POST " + svc + "/builds":                       "build.start",
		"POST " + svc + "/builds/{build}/cancel":        "build.cancel",
		"POST " + svc + "/errors/{fingerprint}/resolve": "error.resolve",
		"PATCH " + addon:                                "addon.update",
		"PUT " + addon + "/placement":                   "addon.placement.set",
		"POST " + addon + "/repair-password":            "addon.password_repair",
		"POST /api/needs/{id}/dismiss":                  "need.dismiss",
		"DELETE /api/needs/{id}/dismiss":                "need.undismiss",
		"POST /api/admin/vulns/scan-all":                "vulns.scan",
	}
}()

// routeAudit is the action and message of a fallback row: the typed action
// and, for a route a change request can describe, that description ("set
// variable FOO on web"); else the route and the path.
func routeAudit(rc *chi.Context, route, path string) (string, string) {
	action, ok := routeActions[route]
	if !ok {
		action = "api " + route
	}
	if rc != nil {
		params := make(map[string]string, len(rc.URLParams.Keys))
		for i, k := range rc.URLParams.Keys {
			params[k] = rc.URLParams.Values[i]
		}
		if msg := httphandlers.DescribeRoute(route, params); msg != "" {
			return action, msg
		}
	}
	method, _, _ := strings.Cut(route, " ")
	return action, method + " " + path
}

// probes are POSTs that only look: the Settings tab sends one to find a
// health path just by being opened, which buried real changes in the trail.
var probes = map[string]bool{
	"POST /api/projects/{project}/services/{service}/healthcheck/test": true,
}

// personal: what a caller keeps for themselves (a WebSocket ticket, their
// dashboard preferences, their notification feed) changes nothing of the
// platform's.
func personal(path string) bool {
	return path == "/api/ws/ticket" || strings.HasPrefix(path, "/api/me/") || strings.HasPrefix(path, "/api/notifications/feed")
}

// statusWriter records the status a handler answered with.
type statusWriter struct {
	http.ResponseWriter
	code  int
	wrote bool
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if !w.wrote && code >= http.StatusOK {
		w.code, w.wrote = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
