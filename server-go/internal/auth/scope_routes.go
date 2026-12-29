package auth

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
)

// ErrScope is a request the token's scope refuses.
var ErrScope = errors.New("this API token's scope does not allow this request")

// ErrEnvAccess is a request the caller's own environment limit refuses.
var ErrEnvAccess = errors.New("your environment access does not allow this request")

// scopedRoutes is every route a scoped token may call, with the access
// it needs. Anything absent is refused, so a new route stays closed to
// scoped tokens until it is classified here.
//
// A route with {project} is checked against the token's projects. A route
// without one must either say nothing about projects or filter its answer
// with CallerProjectRole.
//
// Every entry is also classified in envRoutes (scope_env_routes.go) for
// tokens limited to environments.
//
// Out of every scope on purpose: tokens, users, groups, roles, grants,
// invites, passwords, ssh keys, and everything instance-wide.
var scopedRoutes = map[string]Access{
	"GET /api/auth/session":     AccessRead,
	"GET /api/users/profile":    AccessRead,
	"GET /api/status":           AccessRead,
	"GET /api/system/version":   AccessRead,
	"GET /api/openapi.json":     AccessRead,
	"GET /api/projects":         AccessRead,
	"GET /api/projects/summary": AccessRead,
	"GET /api/projects/pulse":   AccessRead,
	"GET /api/insights":         AccessRead,
	"GET /api/errors/summary":   AccessRead,
	"GET /api/uptime":           AccessRead,
	"GET /api/domains/status":   AccessRead,
	"GET /api/vulns":            AccessRead,
	// The "Needs you" list, cost and capacity filter their answer to the
	// caller's projects; dismissing is the caller's own view only.
	"GET /api/needs":                   AccessRead,
	"POST /api/needs/{id}/dismiss":     AccessRead,
	"DELETE /api/needs/{id}/dismiss":   AccessRead,
	"GET /api/fixes":                   AccessRead,
	"GET /api/cost":                    AccessRead,
	"GET /api/capacity":                AccessRead,
	"GET /api/projects/{project}/cost": AccessRead,
	// A fix is the API call it stands for, made through the router with
	// the same token, so that call is checked against this table again.
	"POST /api/projects/{project}/fixes/{playbook}": AccessRead,
	// Filtered by CallerProjectRole: a project's entries need a role in it.
	"GET /api/trash": AccessRead,
	// The caller's own requests and those of projects they administer;
	// deciding checks the admin role of the request's project, and
	// approving replays the request with this same token.
	"GET /api/change-requests":               AccessRead,
	"GET /api/change-requests/{id}":          AccessRead,
	"POST /api/change-requests/{id}/approve": AccessFull,
	"POST /api/change-requests/{id}/reject":  AccessFull,
	// The env's own project decides (requireEnvAccessAnyNS).
	"GET /api/kubernetes/envs/{env}/metrics":    AccessRead,
	"GET /api/kubernetes/envs/{env}/timeseries": AccessRead,
	// The tools call the API with the same token, so each call is checked
	// against this table again.
	"POST /mcp": AccessRead,
	// Refuses a path the scope could not open (checkWSPath).
	"POST /api/ws/ticket": AccessRead,
	// The token replaces itself with one of the same scope.
	"POST /api/tokens/self/renew": AccessRead,
	// Only the changes of a session the token made itself. Each undo
	// step is a revision revert through the router with the same token,
	// checked against this table again, and a revert needs full access.
	"GET /api/sessions":                 AccessRead,
	"GET /api/sessions/{session}":       AccessRead,
	"POST /api/sessions/{session}/undo": AccessFull,

	"GET /ws/projects/{project}/services/{service}/logs":     AccessRead,
	"GET /ws/projects/{project}/services/{service}/terminal": AccessFull,
	// One command in a live pod (kuso exec, kuso cp): like a run.
	"GET /ws/projects/{project}/services/{service}/exec":    AccessFull,
	"GET /ws/projects/{project}/addons/{addon}/portforward": AccessFull,

	// Reads: viewer-level answers with no env values, secrets or commands.
	"GET /api/projects/{project}":                                                 AccessRead,
	"GET /api/projects/{project}/metrics":                                         AccessRead,
	"GET /api/projects/{project}/top":                                             AccessRead,
	"GET /api/projects/{project}/uptime":                                          AccessRead,
	"GET /api/projects/{project}/vulns":                                           AccessRead,
	"GET /api/projects/{project}/builds/latest":                                   AccessRead,
	"GET /api/projects/{project}/logs/search":                                     AccessRead,
	"GET /api/projects/{project}/errors/summary":                                  AccessRead,
	"GET /api/projects/{project}/envs":                                            AccessRead,
	"GET /api/projects/{project}/previews":                                        AccessRead,
	"GET /api/projects/{project}/envs/{env}":                                      AccessRead,
	"GET /api/projects/{project}/env-groups":                                      AccessRead,
	"GET /api/projects/{project}/env-groups/{name}":                               AccessRead,
	"GET /api/projects/{project}/notifications/mute":                              AccessRead,
	"GET /api/projects/{project}/services":                                        AccessRead,
	"GET /api/projects/{project}/services/{service}":                              AccessRead,
	"GET /api/projects/{project}/services/{service}/builds":                       AccessRead,
	"GET /api/projects/{project}/services/{service}/rehearsals":                   AccessRead,
	"GET /api/projects/{project}/services/{service}/rehearsals/{id}":              AccessRead,
	"GET /api/projects/{project}/services/{service}/logs":                         AccessRead,
	"GET /api/projects/{project}/services/{service}/logs/search":                  AccessRead,
	"GET /api/projects/{project}/services/{service}/errors":                       AccessRead,
	"GET /api/projects/{project}/services/{service}/deploy-checks":                AccessRead,
	"GET /api/projects/{project}/services/{service}/fix-brief":                    AccessRead,
	"GET /api/projects/{project}/services/{service}/errors/{fingerprint}":         AccessRead,
	"GET /api/projects/{project}/services/{service}/pods":                         AccessRead,
	"GET /api/projects/{project}/services/{service}/crash":                        AccessRead,
	"GET /api/projects/{project}/services/{service}/events":                       AccessRead,
	"GET /api/projects/{project}/services/{service}/drift":                        AccessRead,
	"GET /api/projects/{project}/services/{service}/usage/history":                AccessRead,
	"GET /api/projects/{project}/services/{service}/envs/{env}/domains/status":    AccessRead,
	"GET /api/projects/{project}/services/{service}/envs/{env}/access":            AccessRead,
	"GET /api/projects/{project}/services/{service}/envs/{env}/overrides":         AccessRead,
	"GET /api/projects/{project}/services/{service}/envs/{env}/resolved":          AccessFull,
	"GET /api/projects/{project}/services/{service}/envs/{env}/serving-revert":    AccessFull,
	"POST /api/projects/{project}/services/{service}/envs/{env}/serving-revert":   AccessFull,
	"GET /api/projects/{project}/services/{service}/vulns":                        AccessRead,
	"GET /api/projects/{project}/services/{service}/vulns/policy":                 AccessRead,
	"GET /api/projects/{project}/services/{service}/vulns/ignores":                AccessRead,
	"GET /api/projects/{project}/addons":                                          AccessRead,
	"GET /api/projects/{project}/addons/{addon}/pods":                             AccessRead,
	"GET /api/projects/{project}/addons/{addon}/backups":                          AccessRead,
	"GET /api/projects/{project}/addons/{addon}/backups/jobs":                     AccessRead,
	"GET /api/projects/{project}/crons/{name}/runs":                               AccessRead,
	"GET /api/projects/{project}/crons/{name}/runs/{run}/logs":                    AccessRead,
	"GET /api/projects/{project}/services/{service}/crons/{name}/runs":            AccessRead,
	"GET /api/projects/{project}/services/{service}/crons/{name}/runs/{run}/logs": AccessRead,
	"GET /api/projects/{project}/addons/{addon}/pitr":                             AccessRead,
	"GET /api/projects/{project}/addons/{addon}/vulns":                            AccessRead,
	"GET /api/projects/{project}/addons/{addon}/vulns/ignores":                    AccessRead,
	"GET /api/projects/{project}/requests":                                        AccessRead,
	"GET /api/projects/{project}/services/{service}/requests":                     AccessRead,
	"GET /api/projects/{project}/addons/{addon}/upgrade":                          AccessRead,

	// Service volume backups.
	"GET /api/projects/{project}/services/{service}/volumes/backups":                     AccessRead,
	"GET /api/projects/{project}/services/{service}/volumes/{volume}/backups":            AccessRead,
	"GET /api/projects/{project}/services/{service}/volumes/{volume}/backups/jobs/{job}": AccessRead,
	"POST /api/projects/{project}/services/{service}/volumes/{volume}/backups/run":       AccessFull,
	"POST /api/projects/{project}/services/{service}/volumes/{volume}/backups/restore":   AccessFull,
	"GET /api/projects/{project}/services/{service}/volumes/{volume}/backups/object":     AccessFull,
	"GET /api/projects/{project}/addons/{addon}/events":                                  AccessRead,
	"GET /api/projects/{project}/addons/{addon}/logs":                                    AccessRead,

	// Deploys of what the service is already configured to run.
	"POST /api/projects/{project}/services/{service}/builds":                            AccessDeploy,
	"POST /api/projects/{project}/services/{service}/builds/{build}/cancel":             AccessDeploy,
	"POST /api/projects/{project}/services/{service}/builds/{build}/rollback":           AccessDeploy,
	"POST /api/projects/{project}/services/{service}/builds/{build}/retry-release":      AccessDeploy,
	"POST /api/projects/{project}/services/{service}/restart":                           AccessDeploy,
	"POST /api/projects/{project}/services/{service}/envs/{env}/domains/{host}/reissue": AccessDeploy,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/image":                   AccessDeploy,
	"POST /api/projects/{project}/services/{service}/promote":                           AccessDeploy,
	"DELETE /api/projects/{project}/services/{service}/envs/{env}/image":                AccessFull,
	"GET /api/projects/{project}/services/{service}/files":                              AccessFull,
	"PUT /api/projects/{project}/services/{service}/files":                              AccessFull,
	"DELETE /api/projects/{project}/services/{service}/files":                           AccessFull,
	// Copies production's data into a pod running the image: admin only.
	"POST /api/projects/{project}/services/{service}/rehearsals": AccessFull,

	// Project-limited full tokens: the rest of one project's surface.
	"PATCH /api/projects/{project}":                                             AccessFull,
	"DELETE /api/projects/{project}":                                            AccessFull,
	"POST /api/projects/{project}/stop":                                         AccessFull,
	"POST /api/projects/{project}/start":                                        AccessFull,
	"POST /api/projects/{project}/apply":                                        AccessFull,
	"GET /api/projects/{project}/spec":                                          AccessFull,
	"POST /api/projects/{project}/export":                                       AccessFull,
	"PUT /api/projects/{project}/notifications/mute":                            AccessFull,
	"DELETE /api/projects/{project}/notifications/mute":                         AccessFull,
	"GET /api/projects/{project}/env-isolation":                                 AccessFull,
	"PUT /api/projects/{project}/env-isolation":                                 AccessFull,
	"POST /api/projects/{project}/env-isolation/stamp":                          AccessFull,
	"GET /api/projects/{project}/revisions/{kind}/{name}":                       AccessFull,
	"GET /api/projects/{project}/revisions/{id}":                                AccessFull,
	"POST /api/projects/{project}/revisions/{id}/revert":                        AccessFull,
	"DELETE /api/projects/{project}/envs/{env}":                                 AccessFull,
	"POST /api/projects/{project}/env-groups":                                   AccessFull,
	"DELETE /api/projects/{project}/env-groups/{name}":                          AccessFull,
	"PATCH /api/projects/{project}/env-groups/{name}/services/{service}/branch": AccessFull,
	"GET /api/projects/{project}/shared-secrets":                                AccessFull,
	"PUT /api/projects/{project}/shared-secrets":                                AccessFull,
	"DELETE /api/projects/{project}/shared-secrets/{key}":                       AccessFull,
	"GET /api/projects/{project}/registry-credentials":                          AccessFull,
	"POST /api/projects/{project}/registry-credentials":                         AccessFull,
	"DELETE /api/projects/{project}/registry-credentials/{registry}":            AccessFull,
	"GET /api/projects/{project}/crons":                                         AccessRead,
	"POST /api/projects/{project}/crons":                                        AccessFull,
	"PATCH /api/projects/{project}/crons/{name}":                                AccessFull,
	"DELETE /api/projects/{project}/crons/{name}":                               AccessFull,
	"POST /api/projects/{project}/crons/{name}/run":                             AccessFull,
	"POST /api/projects/{project}/services/{service}/crons/{name}/run":          AccessFull,
	"GET /api/projects/{project}/runs/{run}":                                    AccessFull,
	"POST /api/projects/{project}/runs/{run}/cancel":                            AccessFull,
	"DELETE /api/projects/{project}/runs/{run}":                                 AccessFull,
	// Sandboxes: the list and one sandbox's settings hold no values; the
	// rest run code or change one.
	"GET /api/projects/{project}/sandboxes":                   AccessRead,
	"POST /api/projects/{project}/sandboxes":                  AccessFull,
	"GET /api/projects/{project}/sandboxes/{sandbox}":         AccessRead,
	"POST /api/projects/{project}/sandboxes/{sandbox}/extend": AccessFull,
	"POST /api/projects/{project}/sandboxes/{sandbox}/exec":   AccessFull,
	"GET /api/projects/{project}/sandboxes/{sandbox}/logs":    AccessFull,
	"DELETE /api/projects/{project}/sandboxes/{sandbox}":      AccessFull,

	"POST /api/projects/{project}/services":                                          AccessFull,
	"POST /api/projects/{project}/services/{service}/exec":                           AccessFull,
	"PATCH /api/projects/{project}/services/{service}":                               AccessFull,
	"DELETE /api/projects/{project}/services/{service}":                              AccessFull,
	"POST /api/projects/{project}/services/{service}/domains":                        AccessFull,
	"DELETE /api/projects/{project}/services/{service}/domains/{host}":               AccessFull,
	"PUT /api/projects/{project}/services/{service}/env-vars/{name}":                 AccessFull,
	"DELETE /api/projects/{project}/services/{service}/env-vars/{name}":              AccessFull,
	"POST /api/projects/{project}/services/{service}/changes":                        AccessFull,
	"POST /api/projects/{project}/services/{service}/rename":                         AccessFull,
	"GET /api/projects/{project}/services/{service}/env":                             AccessRead,
	"POST /api/projects/{project}/services/{service}/env":                            AccessFull,
	"GET /api/projects/{project}/services/{service}/env/detected":                    AccessFull,
	"GET /api/projects/{project}/services/{service}/env-example":                     AccessFull,
	"GET /api/projects/{project}/services/{service}/branches":                        AccessFull,
	"GET /api/projects/{project}/services/{service}/image-check":                     AccessFull,
	"GET /api/projects/{project}/services/{service}/shared-env-keys":                 AccessRead,
	"PUT /api/projects/{project}/services/{service}/shared-env-keys":                 AccessFull,
	"GET /api/projects/{project}/services/{service}/subscribed-addons":               AccessFull,
	"PUT /api/projects/{project}/services/{service}/subscribed-addons":               AccessFull,
	"POST /api/projects/{project}/services/{service}/envs":                           AccessFull,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/domains":              AccessFull,
	"POST /api/projects/{project}/services/{service}/envs/{env}/domains":             AccessFull,
	"DELETE /api/projects/{project}/services/{service}/envs/{env}/domains/{host}":    AccessFull,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}":      AccessFull,
	"DELETE /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}":   AccessFull,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/password":             AccessFull,
	"DELETE /api/projects/{project}/services/{service}/envs/{env}/password":          AccessFull,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/ip-allowlist":         AccessFull,
	"DELETE /api/projects/{project}/services/{service}/envs/{env}/ip-allowlist":      AccessFull,
	"GET /api/projects/{project}/previews/password":                                  AccessRead,
	"PUT /api/projects/{project}/previews/password":                                  AccessFull,
	"DELETE /api/projects/{project}/previews/password":                               AccessFull,
	"PUT /api/projects/{project}/services/{service}/envs/{env}/maintenance":          AccessFull,
	"PATCH /api/projects/{project}/services/{service}/envs/{env}/overrides":          AccessFull,
	"POST /api/projects/{project}/services/{service}/wake":                           AccessFull,
	"POST /api/projects/{project}/services/{service}/stop":                           AccessFull,
	"POST /api/projects/{project}/services/{service}/start":                          AccessFull,
	"POST /api/projects/{project}/services/{service}/healthcheck/test":               AccessFull,
	"GET /api/projects/{project}/services/{service}/secrets":                         AccessFull,
	"POST /api/projects/{project}/services/{service}/secrets":                        AccessFull,
	"POST /api/projects/{project}/services/{service}/secrets/generate":               AccessFull,
	"DELETE /api/projects/{project}/services/{service}/secrets/{key}":                AccessFull,
	"GET /api/projects/{project}/services/{service}/deploy-hook":                     AccessFull,
	"POST /api/projects/{project}/services/{service}/deploy-hook":                    AccessFull,
	"DELETE /api/projects/{project}/services/{service}/deploy-hook":                  AccessFull,
	"GET /api/projects/{project}/services/{service}/runs":                            AccessFull,
	"POST /api/projects/{project}/services/{service}/runs":                           AccessFull,
	"GET /api/projects/{project}/services/{service}/envs/{env}/runs":                 AccessFull,
	"POST /api/projects/{project}/services/{service}/envs/{env}/runs":                AccessFull,
	"GET /api/projects/{project}/services/{service}/crons":                           AccessRead,
	"POST /api/projects/{project}/services/{service}/crons":                          AccessFull,
	"GET /api/projects/{project}/services/{service}/crons/{name}":                    AccessFull,
	"PATCH /api/projects/{project}/services/{service}/crons/{name}":                  AccessFull,
	"DELETE /api/projects/{project}/services/{service}/crons/{name}":                 AccessFull,
	"POST /api/projects/{project}/services/{service}/crons/{name}/sync":              AccessFull,
	"GET /api/projects/{project}/services/{service}/crons/{name}/source":             AccessFull,
	"POST /api/projects/{project}/services/{service}/errors/{fingerprint}/resolve":   AccessFull,
	"DELETE /api/projects/{project}/services/{service}/errors/{fingerprint}/resolve": AccessFull,
	"POST /api/projects/{project}/services/{service}/vulns/scan":                     AccessFull,
	"PUT /api/projects/{project}/services/{service}/vulns/policy":                    AccessFull,
	"POST /api/projects/{project}/services/{service}/vulns/ignores":                  AccessFull,
	"DELETE /api/projects/{project}/services/{service}/vulns/ignores/{id}":           AccessFull,

	"POST /api/projects/{project}/addons":          AccessFull,
	"PATCH /api/projects/{project}/addons/{addon}": AccessFull,
	"GET /api/projects/{project}/retained-addons":  AccessFull,
	// The recycle bin: the handlers check the role and the production rule.
	"GET /api/projects/{project}/trash":                                 AccessRead,
	"POST /api/projects/{project}/trash/{id}/restore":                   AccessFull,
	"DELETE /api/projects/{project}/trash/{id}":                         AccessFull,
	"POST /api/projects/{project}/addons/{addon}/reattach":              AccessFull,
	"DELETE /api/projects/{project}/addons/{addon}":                     AccessFull,
	"PUT /api/projects/{project}/addons/{addon}/placement":              AccessFull,
	"GET /api/projects/{project}/addons/{addon}/secret-keys":            AccessFull,
	"GET /api/projects/{project}/addons/{addon}/secret":                 AccessFull,
	"POST /api/projects/{project}/addons/{addon}/resync-external":       AccessFull,
	"POST /api/projects/{project}/addons/{addon}/resync-instance":       AccessFull,
	"POST /api/projects/{project}/addons/{addon}/repair-password":       AccessFull,
	"POST /api/projects/{project}/addons/{addon}/restart":               AccessFull,
	"POST /api/projects/{project}/addons/{addon}/rotate-password":       AccessFull,
	"POST /api/projects/{project}/addons/{addon}/harden-role":           AccessFull,
	"POST /api/projects/{project}/addons/{addon}/s3/rotate-credentials": AccessFull,
	"POST /api/projects/{project}/addons/{addon}/s3/revoke-previous":    AccessFull,
	"POST /api/projects/{project}/addons/{addon}/public-tcp":            AccessFull,
	"DELETE /api/projects/{project}/addons/{addon}/public-tcp":          AccessFull,
	"POST /api/projects/{project}/addons/{addon}/backups/restore":       AccessFull,
	"POST /api/projects/{project}/addons/{addon}/backups/run":           AccessFull,
	"PUT /api/projects/{project}/addons/{addon}/pitr":                   AccessFull,
	"POST /api/projects/{project}/addons/{addon}/pitr/restore":          AccessFull,
	"DELETE /api/projects/{project}/addons/{addon}/pitr/archive":        AccessFull,
	"POST /api/projects/{project}/addons/{addon}/upgrade":               AccessFull,
	"POST /api/projects/{project}/addons/{addon}/upgrade/switch":        AccessFull,
	"POST /api/projects/{project}/addons/{addon}/upgrade/rollback":      AccessFull,
	"POST /api/projects/{project}/addons/{addon}/backups/drill":         AccessFull,
	"GET /api/projects/{project}/addons/{addon}/backups/drill/{job}":    AccessFull,
	"GET /api/projects/{project}/addons/{addon}/backups/jobs/{job}":     AccessFull,
	"GET /api/projects/{project}/addons/{addon}/backups/object":         AccessFull,
	"GET /api/projects/{project}/addons/{addon}/backups/download":       AccessFull,
	"GET /api/projects/{project}/addons/{addon}/sql/databases":          AccessRead,
	"GET /api/projects/{project}/addons/{addon}/sql/tables":             AccessRead,
	"GET /api/projects/{project}/addons/{addon}/sql/columns":            AccessRead,
	"GET /api/projects/{project}/addons/{addon}/sql/rows":               AccessRead,
	"POST /api/projects/{project}/addons/{addon}/sql/query":             AccessRead,
	"POST /api/projects/{project}/addons/{addon}/sql/rows":              AccessFull,
	"PATCH /api/projects/{project}/addons/{addon}/sql/rows":             AccessFull,
	"DELETE /api/projects/{project}/addons/{addon}/sql/rows":            AccessFull,
	"POST /api/projects/{project}/addons/{addon}/vulns/scan":            AccessFull,
	"POST /api/projects/{project}/addons/{addon}/vulns/update-image":    AccessFull,
	"POST /api/projects/{project}/addons/{addon}/vulns/ignores":         AccessFull,
	"DELETE /api/projects/{project}/addons/{addon}/vulns/ignores/{id}":  AccessFull,

	// Staged edits hold plain variable values: full access to read too.
	"GET /api/projects/{project}/staged":              AccessFull,
	"DELETE /api/projects/{project}/staged":           AccessFull,
	"PUT /api/projects/{project}/staged/{service}":    AccessFull,
	"DELETE /api/projects/{project}/staged/{service}": AccessFull,
}

// ScopedRoutes returns a copy of the route table, keyed "METHOD pattern".
func ScopedRoutes() map[string]Access {
	out := make(map[string]Access, len(scopedRoutes))
	for k, v := range scopedRoutes {
		out[k] = v
	}
	return out
}

// ReadRoute reports whether the route table classifies method and pattern
// as a read: a scoped token with read access may call it. A POST can be one
// (a SQL SELECT in a read-only transaction, a fix replayed through the router).
func ReadRoute(method, pattern string) bool {
	return scopedRoutes[method+" "+pattern] == AccessRead
}

// CheckTokenScope refuses a request the caller's token scope does not
// cover, and one a person whose access to the project is limited to
// environments makes on a route that isn't one environment's. It reads the
// route chi already matched, so it must run after routing: inside a Group,
// or from a handler. Middleware and the WebSocket upgraders both call it.
func CheckTokenScope(r *http.Request, c *Claims) error {
	if c == nil {
		return nil
	}
	pattern := ""
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		pattern = rctx.RoutePattern()
	}
	if c.Scope != nil {
		if err := c.Scope.check(r.Method, pattern, chi.URLParam(r, "project")); err != nil {
			return err
		}
		c.readRoute = ProductionReadRoute(r.Method, pattern)
	}
	c.gateProduction(r, pattern)
	rule := envRoutes[r.Method+" "+pattern]
	if rule == EnvMetadata {
		c.env = envMetadata
	}
	// The caller's own list of projects is not the project's.
	if rule == EnvRefused && strings.Contains(pattern, "{project}") && !strings.HasPrefix(pattern, "/api/me/") {
		if p := chi.URLParam(r, "project"); c.ownerLimited(p) && c.baseRole(p) == "" {
			return fmt.Errorf("%w: %s; this request isn't limited to one environment and could affect production", ErrEnvAccess, c.EnvLimitString(p))
		}
	}
	return nil
}

// productionValueRoutes are reads a read token may make that show values,
// data or credentials. A ReadProduction scope reads production through the
// rest of the read routes, never these.
var productionValueRoutes = map[string]bool{
	"GET /api/projects/{project}/services/{service}/env":               true,
	"GET /api/projects/{project}/services/{service}/shared-env-keys":   true,
	"GET /api/projects/{project}/services/{service}/envs/{env}/access": true,
	"GET /api/projects/{project}/previews/password":                    true,
	"GET /api/projects/{project}/addons/{addon}/sql/databases":         true,
	"GET /api/projects/{project}/addons/{addon}/sql/tables":            true,
	"GET /api/projects/{project}/addons/{addon}/sql/columns":           true,
	"GET /api/projects/{project}/addons/{addon}/sql/rows":              true,
}

// ProductionReadRoute reports whether a ReadProduction scope may answer
// method and pattern from production: a GET a read token may call that
// shows no values. Everything else stays to the scope's environments.
func ProductionReadRoute(method, pattern string) bool {
	key := method + " " + pattern
	return method == http.MethodGet && scopedRoutes[key] == AccessRead && !productionValueRoutes[key]
}

// RefusedOnlyForEnvironments reports whether the caller's token is limited
// to environments and the same token without that limit would be allowed
// method and pattern on project.
func (c *Claims) RefusedOnlyForEnvironments(method, pattern, project string) bool {
	if c == nil || !c.Scope.EnvLimited() {
		return false
	}
	wide := *c.Scope
	wide.Environments = nil
	return wide.check(method, pattern, project) == nil
}

// OwnerEdits reports whether the token's owner holds the editor or admin
// role on project, on every environment or on some.
func (c *Claims) OwnerEdits(project string) bool {
	if c == nil {
		return false
	}
	edits := func(r db.ProjectRole) bool { return r == db.ProjectRoleEditor || r == db.ProjectRoleAdmin }
	return edits(c.baseRole(project)) || slices.ContainsFunc(c.limits(project), func(m db.ProjectMembership) bool { return edits(m.Role) })
}

func (s *TokenScope) check(method, pattern, project string) error {
	need, ok := scopedRoutes[method+" "+pattern]
	if !ok {
		return fmt.Errorf("%w: the token has %s; no limited token may call %s %s, so use your own login", ErrScope, s, method, pattern)
	}
	if s.Access.rank() < need.rank() {
		return fmt.Errorf("%w: the token has %s; this needs %s access", ErrScope, s, need)
	}
	if strings.Contains(pattern, "{project}") && !s.AllowsProject(project) {
		return fmt.Errorf("%w: the token has %s; this needs a token that includes project %q", ErrScope, s, project)
	}
	if s.EnvLimited() && envRoutes[method+" "+pattern] == EnvRefused {
		return fmt.Errorf("%w: the token has %s; this request isn't limited to one environment and could affect production", ErrScope, s)
	}
	return nil
}

// CheckWSPath refuses a WebSocket ticket for a path the scope could not
// open; nil for unscoped callers.
func (c *Claims) CheckWSPath(path string) error {
	if c.Scope == nil {
		return nil
	}
	for key := range scopedRoutes {
		pattern, ok := strings.CutPrefix(key, http.MethodGet+" ")
		if !ok || !strings.HasPrefix(pattern, "/ws/") {
			continue
		}
		if project, ok := matchPattern(pattern, path); ok {
			return c.Scope.check(http.MethodGet, pattern, project)
		}
	}
	return c.Scope.check(http.MethodGet, path, "")
}

func matchPattern(pattern, path string) (project string, ok bool) {
	ps, segs := strings.Split(pattern, "/"), strings.Split(path, "/")
	if len(ps) != len(segs) {
		return "", false
	}
	for i, p := range ps {
		switch {
		case p == "{project}":
			project = segs[i]
		case strings.HasPrefix(p, "{"):
		case p != segs[i]:
			return "", false
		}
	}
	return project, true
}
