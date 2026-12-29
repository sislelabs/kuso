// Package handlers — authz helpers shared across handlers.
//
// Two gates, used in slightly different shapes:
//
//  1. requireAdmin / requirePerm — instance-level permission checks.
//     A handler that mutates platform state (users, groups, roles, nodes,
//     tokens, etc.) calls one of these at the top to 401/403 callers
//     without the perm. The gate writes the response, so on a false
//     return the handler must just return.
//
//  2. requireProjectAccess — project-scoped ownership check. A handler
//     that operates on a {project} path param (and optionally a
//     {service}, {env}, {addon} child) calls this to confirm the caller
//     has a ProjectMembership on that project. Admins bypass.
//
// Both gates resolve tenancy from the DB on every request; we accept the
// SQLite hit because it's the only way to be sure of an up-to-date role
// after a group change. Callers pass *db.DB; handlers that don't have it
// (a few legacy ones) skip the check, which is the same behaviour the
// rest of the codebase already had.
package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/projects"
)

// requirePerm 401s requests with no claims and 403s requests whose
// claims don't carry want. Returns false when the response was already
// written, so the handler should `return` immediately.
func requirePerm(w http.ResponseWriter, r *http.Request, want auth.Permission) bool {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if !auth.Has(claims.Permissions, want) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	return true
}

// requireAdmin is the common shorthand. settings:admin is the perm an
// instance admin always carries.
func requireAdmin(w http.ResponseWriter, r *http.Request) bool {
	return requirePerm(w, r, auth.PermSettingsAdmin)
}

// requireNotPending 403s callers who are authenticated but have no
// access yet: an open OAuth sign-up lands with a valid session and no
// grants. Instance admins and instance editors (projects:create, they
// need the repo probes to create their first project) pass on claims;
// everyone else needs at least one project grant.
func requireNotPending(ctx context.Context, w http.ResponseWriter, dbConn *db.DB) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if auth.Has(claims.Permissions, auth.PermSettingsAdmin) || auth.Has(claims.Permissions, auth.PermProjectsCreate) {
		return true
	}
	if dbConn == nil {
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
	if err != nil || auth.IsPending(tenancy) {
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	return true
}

// RequireNotPending is the middleware form of requireNotPending, for
// routes whose handler has no DB of its own.
func RequireNotPending(dbConn *db.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !requireNotPending(r.Context(), w, dbConn) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// actingUserID returns the ID of the authenticated caller, or "" if no
// claims are present. Used to spare the acting admin from bulk token
// invalidations they themselves triggered (so editing a group you're
// in doesn't log you out).
func actingUserID(r *http.Request) string {
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		return claims.UserID
	}
	return ""
}

// AdminOnly is the middleware form of requireAdmin — wrap a chi.Group
// with it to gate every route inside in one place. Cuts the
// "did I forget the gate on this method" footgun that produced the
// audit-handler / notifications-feed regressions. Exported so
// router.go (different package) can reuse the same middleware.
func AdminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requireAdmin(w, r) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireUserWrite gates user/group/role/token mutations. user:write is
// granted to instance admins. Kept separate from settings:admin so the
// matrix can later split (e.g. a "user manager" role that doesn't see
// billing).
func requireUserWrite(w http.ResponseWriter, r *http.Request) bool {
	return requirePerm(w, r, auth.PermUserWrite)
}

// requireUserListRead gates the user and group lists: instance admins,
// plus delegated user managers (user:write), who can't manage users they
// can't list.
func requireUserListRead(w http.ResponseWriter, r *http.Request) bool {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if auth.Has(claims.Permissions, auth.PermSettingsAdmin) || auth.Has(claims.Permissions, auth.PermUserWrite) {
		return true
	}
	writeErr(w, http.StatusForbidden, "forbidden")
	return false
}

// errGrantForbidden marks an access-management write that would let a
// non-admin confer more than it holds, or change its own access.
var errGrantForbidden = errors.New("forbidden")

// checkGrant is the delegation rule for every write that confers access
// (roles, instance roles, group membership, invites, project grants).
// Instance admins may grant anything. Everyone else may grant only a
// subset of callerPerms, and never to themselves: user:write alone must
// not be a path to settings:admin. targetUserID "" means the grant has
// no single user target (a group, an invite, a role definition).
func checkGrant(r *http.Request, targetUserID string, callerPerms, grant []string) error {
	claims, ok := auth.ClaimsFromContext(r.Context())
	if !ok {
		return fmt.Errorf("%w: unauthenticated", errGrantForbidden)
	}
	if auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		return nil
	}
	if targetUserID != "" && targetUserID == claims.UserID {
		return fmt.Errorf("%w: cannot change your own access", errGrantForbidden)
	}
	if missing := auth.MissingGrantPermission(callerPerms, grant); missing != "" {
		return fmt.Errorf("%w: granting %s requires holding it yourself", errGrantForbidden, missing)
	}
	return nil
}

// requireGrant applies checkGrant against the caller's instance-level
// perms and writes a 403 on violation. Returns false when the response
// was already written.
func requireGrant(w http.ResponseWriter, r *http.Request, targetUserID string, grant []string) bool {
	var callerPerms []string
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok {
		callerPerms = claims.Permissions
	}
	return writeGrantErr(w, checkGrant(r, targetUserID, callerPerms, grant))
}

func writeGrantErr(w http.ResponseWriter, err error) bool {
	if err == nil {
		return true
	}
	if errors.Is(err, errGrantForbidden) {
		writeErr(w, http.StatusForbidden, err.Error())
	} else {
		writeErr(w, http.StatusInternalServerError, "internal")
	}
	return false
}

// requireGrantOverUser gates acting on or AS another user (deactivate,
// delete, role change, password reset, minting their token): a non-admin
// may only do it to a user it outranks. That means the target is not an
// instance admin, its instance perms are a subset of the caller's, and
// on every project the target holds a grant the caller holds at least
// the same role. Project grants count: a project admin's account is
// worth as much as their project, whatever their instance perms.
func requireGrantOverUser(w http.ResponseWriter, r *http.Request, d *db.DB, targetUserID string) bool {
	return writeGrantErr(w, checkOverUser(r, d, targetUserID))
}

func checkOverUser(r *http.Request, d *db.DB, targetUserID string) error {
	ctx := r.Context()
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return fmt.Errorf("%w: unauthenticated", errGrantForbidden)
	}
	if auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		return nil
	}
	target, err := d.ListUserTenancyCached(ctx, targetUserID)
	if err != nil {
		return err
	}
	if target.InstanceRole == db.InstanceRoleAdmin {
		return fmt.Errorf("%w: target is an instance admin", errGrantForbidden)
	}
	perms, err := auth.EffectivePermissions(ctx, d, targetUserID)
	if err != nil {
		return err
	}
	if missing := auth.MissingGrantPermission(claims.Permissions, perms); missing != "" {
		return fmt.Errorf("%w: target holds %s, which you don't", errGrantForbidden, missing)
	}
	return checkOutranksProjects(ctx, d, claims.UserID, target.ProjectMemberships)
}

// requireGrantOverGroup gates changing or removing a group's access
// (tenancy, instance role, membership, deletion): a non-admin may only
// touch a group whose instance role and project grants it holds itself.
func requireGrantOverGroup(w http.ResponseWriter, r *http.Request, d *db.DB, groupID string) bool {
	return writeGrantErr(w, checkOverGroup(r, d, groupID))
}

func checkOverGroup(r *http.Request, d *db.DB, groupID string) error {
	ctx := r.Context()
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return fmt.Errorf("%w: unauthenticated", errGrantForbidden)
	}
	if auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		return nil
	}
	t, err := d.GetGroupTenancy(ctx, groupID)
	if errors.Is(err, db.ErrNotFound) {
		return nil // let the handler report the missing group as before
	}
	if err != nil {
		return err
	}
	if t.InstanceRole == db.InstanceRoleAdmin {
		return fmt.Errorf("%w: group confers instance admin", errGrantForbidden)
	}
	if missing := auth.MissingGrantPermission(claims.Permissions, instanceRolePerms(t.InstanceRole)); missing != "" {
		return fmt.Errorf("%w: group confers %s, which you don't hold", errGrantForbidden, missing)
	}
	grants, err := d.GroupProjectRoles(ctx, groupID)
	if errors.Is(err, db.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return checkOutranksProjects(ctx, d, claims.UserID, grants)
}

// checkOutranksProjects requires callerID's effective role on every
// listed project to be at least the listed role.
func checkOutranksProjects(ctx context.Context, d *db.DB, callerID string, target []db.ProjectMembership) error {
	if len(target) == 0 {
		return nil
	}
	caller, err := d.ListUserTenancyCached(ctx, callerID)
	if err != nil {
		return err
	}
	for _, m := range target {
		if !roleAtLeast(auth.ProjectRoleFor(caller, m.Project), m.Role) {
			return fmt.Errorf("%w: target is %s on project %q, which outranks you", errGrantForbidden, m.Role, m.Project)
		}
	}
	return nil
}

// requireRoleGrant gates assigning a custom Role to targetUserID.
func requireRoleGrant(w http.ResponseWriter, r *http.Request, d *db.DB, targetUserID, roleID string) bool {
	perms, err := d.RolePermissions(r.Context(), roleID)
	if err != nil {
		return writeGrantErr(w, err)
	}
	return requireGrant(w, r, targetUserID, perms)
}

// requireGroupGrant gates adding targetUserID to a group, which confers
// the group's instance role.
func requireGroupGrant(w http.ResponseWriter, r *http.Request, d *db.DB, targetUserID, groupID string) bool {
	t, err := d.GetGroupTenancy(r.Context(), groupID)
	if errors.Is(err, db.ErrNotFound) {
		return true // let the handler report the missing group as before
	}
	if err != nil {
		return writeGrantErr(w, err)
	}
	return requireGrant(w, r, targetUserID, instanceRolePerms(t.InstanceRole))
}

// instanceRolePerms is what an instance role confers, per auth.Compute.
func instanceRolePerms(role db.InstanceRole) []string {
	return auth.Compute(db.GroupTenancy{InstanceRole: role})
}

// requireProjectAccess confirms the caller has at least minRole on the
// named project. Admins always pass. On false the response is already
// written.
//
// dbConn may be nil — handlers wired before the tenancy table existed
// pass nil and the function falls back to the legacy "any authenticated
// user" behaviour. Once every handler has *db.DB we can flip this to
// fail-closed.
func requireProjectAccess(
	ctx context.Context, w http.ResponseWriter,
	dbConn *db.DB, project string, minRole db.ProjectRole,
) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	// Admins see everything.
	if auth.CallerIsInstanceAdmin(claims) {
		return true
	}
	if dbConn == nil {
		// Fail closed: an unwired handler is a security bug, not a
		// feature gate. The previous fail-open behaviour let any JWT
		// bypass project-membership checks on any handler that pre-
		// dated the DB plumbing — exploitable today. Logging the call
		// site so the operator notices in production.
		slog.Default().Error("requireProjectAccess called with nil DB — failing closed",
			"project", project, "user", claims.UserID)
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
	if err != nil {
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	role := auth.CallerProjectRole(claims, tenancy, project)
	if role == "" {
		msg := "forbidden"
		if claims.EnvLimited(project) && claims.Scope == nil {
			msg += ": " + auth.ErrEnvAccess.Error() + ": " + claims.EnvLimitString(project) + ", and this isn't limited to one of them"
		}
		writeErr(w, http.StatusForbidden, msg)
		return false
	}
	if !roleAtLeast(role, minRole) {
		if claims.ProductionGated(project) {
			refuseProduction(ctx, w, project)
			return false
		}
		writeErr(w, http.StatusForbidden, "forbidden")
		return false
	}
	return true
}

// callerHasProjectPerm reports whether the request's caller holds a
// project-scoped permission on the named project. It's the single
// resolution path behind the project-scoped secret-bearing gates:
// instance admin → always true; otherwise resolve the caller's
// effective project role (override / inherited / viewer-floor) and check
// the role's perm set. Fail-closed: any resolution error → false.
func callerHasProjectPerm(ctx context.Context, dbConn *db.DB, project string, want auth.Permission) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok {
		return false
	}
	if auth.CallerIsInstanceAdmin(claims) {
		return true // instance admin → admin on every project
	}
	if dbConn == nil {
		return false
	}
	tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
	if err != nil {
		return false
	}
	return auth.CallerHasProjectPerm(claims, tenancy, project, want)
}

// callerCanReadSecrets — may the caller see env VALUES / addon
// connection values / export a project? Admin-only (secrets:read).
func callerCanReadSecrets(ctx context.Context, dbConn *db.DB, project string) bool {
	return callerHasProjectPerm(ctx, dbConn, project, auth.PermSecretsRead)
}

// refuseAdminOnly answers a non-admin's call to something only a project
// admin may do. An API token is told it can't have more than its owner, so
// an agent holding an editor's token doesn't go looking for a wider one.
func refuseAdminOnly(ctx context.Context, w http.ResponseWriter, what string) {
	msg := "forbidden: " + what + " requires the project admin role"
	if c, ok := auth.ClaimsFromContext(ctx); ok && c.Strategy == "token" {
		if c.Scope != nil && c.Scope.Access != auth.AccessFull {
			// The owner may well be an admin: the token's own limit is
			// what refused it, and a wider token is the fix.
			msg += "; this API token has " + c.Scope.String() + ", which never may: a token with full access can, when its owner is a project admin ('kuso setup agent --access full')"
		} else {
			msg += "; an API token never has more than its owner, and this one's owner isn't a project admin here"
		}
	}
	writeErr(w, http.StatusForbidden, msg)
}

// refuseSQL answers a caller callerCanRunSQL refused, saying whether the
// token's own limit or the role behind it is what's missing. A read token
// with data access runs SQL as its owner may (auth.ReadTokenOwnerHas).
func refuseSQL(ctx context.Context, w http.ResponseWriter, dbConn *db.DB, project, what string) {
	msg := "forbidden: " + what + " requires the project admin role"
	c, _ := auth.ClaimsFromContext(ctx)
	switch {
	case c == nil:
	case c.Scope != nil && c.Scope.Access != auth.AccessFull && !(c.Scope.Access == auth.AccessRead && c.Scope.Data):
		msg += fmt.Sprintf("; this API token has %s, which never reads data: a read token with data access can, when its owner is a project admin of %q ('kuso setup agent --project %s --env production --access read', or 'kuso token create --access read --data --project %s')",
			c.Scope, project, project, project)
	case c.Strategy == "token" || c.Scope != nil:
		msg += fmt.Sprintf("; an API token never has more than its owner, and this one's owner isn't a project admin of %q", project)
	case dbConn != nil:
		if tenancy, err := dbConn.ListUserTenancyCached(ctx, c.UserID); err == nil {
			if role := auth.CallerProjectRole(c, tenancy, project); role != "" {
				msg += fmt.Sprintf("; your role on project %q is %s", project, role)
			}
		}
	}
	writeErr(w, http.StatusForbidden, msg)
}

// refuseExecFields answers a non-admin's attempt to set a service field
// that picks code run with the service's secrets (projects.ExecPatchFields).
// That is the same capability as reading the secrets, so it carries the
// same project admin requirement as runs, crons and the pod shell (SEC-1).
func refuseExecFields(w http.ResponseWriter, fields []string) {
	writeErr(w, http.StatusForbidden, fmt.Sprintf(
		"forbidden: changing %s requires the project admin role, because it runs code with the service's secrets or exposes them",
		strings.Join(fields, ", ")))
}

// refuseNewBranch answers a non-admin who picked a branch the service
// doesn't already deploy with those secrets.
func refuseNewBranch(w http.ResponseWriter, service, branch string) {
	writeErr(w, http.StatusForbidden, fmt.Sprintf(
		"forbidden: deploying branch %q of %s requires the project admin role, because its code would run with the service's secrets",
		branch, service))
}

// refuseExecUnlessAdmin writes the exec-field 403 and returns true when
// fields is non-empty and the caller isn't a project admin.
func refuseExecUnlessAdmin(ctx context.Context, w http.ResponseWriter, dbConn *db.DB, project string, fields []string) bool {
	if len(fields) == 0 || callerCanReadSecrets(ctx, dbConn, project) {
		return false
	}
	refuseExecFields(w, fields)
	return true
}

// refuseExecEnvSets gates env writes on a service whose names load or
// choose code (projects.IsExecEnvName) or whose value would expose a
// secret (projects.ExecEnvValueField). Values equal to the stored
// spec.envVars entry don't count. Returns true when it answered.
// auto is for the write whose storage the server chooses.
func (h *ProjectsHandler) refuseExecEnvSets(ctx context.Context, w http.ResponseWriter, project, service string, sets []projects.EnvVar, auto bool) bool {
	if callerCanReadSecrets(ctx, h.DB, project) {
		return false
	}
	cur, err := h.Svc.GetService(ctx, project, service)
	if err != nil {
		h.fail(w, "set env", err)
		return true
	}
	fields := projects.ExecEnvSetFields(cur.Spec.EnvVars, cur.Spec.PublicEnv, sets, h.isService(ctx, project))
	if auto {
		fields = projects.ExecEnvAutoFields(&cur.Spec, sets, h.isService(ctx, project))
	}
	return refuseExecUnlessAdmin(ctx, w, h.DB, project, fields)
}

func (h *ProjectsHandler) isService(ctx context.Context, project string) projects.IsServiceFunc {
	return func(name string) bool {
		svcs, err := h.Svc.ListServices(ctx, project)
		return err == nil && projects.NamesService(project, svcs, name)
	}
}

// callerCanRunSQL — may the caller use the SQL browser (list tables /
// run SELECT)? Admin-only (sql:read) — a SELECT can read any
// secret-bearing app table.
func callerCanRunSQL(ctx context.Context, dbConn *db.DB, project string) bool {
	return callerHasProjectPerm(ctx, dbConn, project, auth.PermSQLRead)
}

// maskEnvValues returns a copy of the env-var slice with every Value
// replaced by a sentinel, used when the caller may write but not read
// env values. Names + valueFrom refs are preserved so the editor UI can
// still show which keys exist and write new values blind.
func maskEnvValues(in []projects.EnvVar) []projects.EnvVar {
	out := make([]projects.EnvVar, len(in))
	for i, e := range in {
		out[i] = e
		if e.Value != "" {
			out[i].Value = envMaskSentinel
		}
		if e.EnvValue != "" {
			out[i].EnvValue = envMaskSentinel
		}
	}
	return out
}

// readTokenOfSecretReader: the caller holds a read token whose owner may
// read env values. It sees the plain ones (maskSecretValues).
func readTokenOfSecretReader(ctx context.Context, dbConn *db.DB, project string) bool {
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok || dbConn == nil {
		return false
	}
	tenancy, err := dbConn.ListUserTenancyCached(ctx, claims.UserID)
	return err == nil && auth.ReadTokenOwnerHas(claims, tenancy, project, auth.PermSecretsRead)
}

// maskSecretValues masks every value but the plain ones: a literal of the
// service spec whose name doesn't look like a secret's, and a managed value
// recorded as written plain, unless the value itself carries a credential
// (a password in a URL or DSN, a webhook URL). References and secrets stay
// masked.
func maskSecretValues(in []projects.EnvVar) []projects.EnvVar {
	out := maskEnvValues(in)
	for i, e := range in {
		if builds.IsBuildSecretLiteral(e.Name, e.Value) || builds.IsBuildSecretLiteral(e.Name, e.EnvValue) {
			continue
		}
		literal := e.Source == "" && e.ValueFrom == nil && !builds.IsSensitiveBuildEnvKey(e.Name)
		if literal || e.Source == "managed-secret" && e.Plain != nil && *e.Plain {
			out[i].Value, out[i].EnvValue = e.Value, e.EnvValue
		}
	}
	return out
}

// envMaskSentinel is what editors see instead of a secret value. Chosen
// so it's visibly a mask, not a plausible real value. Alias of the
// shared projects.EnvMaskSentinel — one constant across packages, so the
// read-path mask and every write-path sentinel guard can never diverge.
const envMaskSentinel = projects.EnvMaskSentinel

// roleAtLeast returns true when have grants at least the want level.
// admin > editor > viewer.
func roleAtLeast(have, want db.ProjectRole) bool {
	rank := func(r db.ProjectRole) int {
		switch r {
		case db.ProjectRoleAdmin:
			return 3
		case db.ProjectRoleEditor:
			return 2
		case db.ProjectRoleViewer:
			return 1
		}
		return 0
	}
	return rank(have) >= rank(want)
}

// WriterRoleCode is the error code of RefuseNonWriters' 403.
const WriterRoleCode = "editor_role_required"

// RefuseNonWriters answers 403 to a change of a project by a caller who
// can't change anything in it, before the route reads the body: a
// non-member or viewer learns nothing from a validation error. The route
// still checks the role it needs. A route the scope table classifies as a
// read (auth.ReadRoute) changes nothing, whatever its method.
func RefuseNonWriters(dbConn *db.DB) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := chi.URLParam(r, "project")
			pattern := chi.RouteContext(r.Context()).RoutePattern()
			claims, ok := auth.ClaimsFromContext(r.Context())
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				ok = false
			}
			// Access limited to environments is judged by the environment
			// the route names (requireEnvScope), which those routes check first.
			if !ok || project == "" || dbConn == nil || auth.CallerIsInstanceAdmin(claims) || claims.EnvLimited(project) ||
				!strings.HasPrefix(pattern, "/api/projects/{project}") || auth.ReadRoute(r.Method, pattern) {
				next.ServeHTTP(w, r)
				return
			}
			tenancy, err := dbConn.ListUserTenancyCached(r.Context(), claims.UserID)
			if err != nil {
				writeErrCode(w, http.StatusForbidden, "forbidden: could not look up your role on project "+project, WriterRoleCode)
				return
			}
			if role := auth.MostProjectRole(claims, tenancy, project); !roleAtLeast(role, db.ProjectRoleEditor) {
				writeErrCode(w, http.StatusForbidden, "forbidden: "+nonWriterReason(claims, project, role), WriterRoleCode)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// nonWriterReason: the token scope check ran first, so a token that gets
// here is refused for its owner's role, never for its own limit.
func nonWriterReason(claims *auth.Claims, project string, role db.ProjectRole) string {
	who := "your role"
	if claims.Scope != nil || claims.Strategy == "token" {
		who = "this API token's owner's role"
	}
	if role == "" {
		role = "none"
	}
	return fmt.Sprintf("%s on project %q is %s; this changes the project and needs the editor role", who, project, role)
}
