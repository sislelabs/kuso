package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// GrantsHandler manages the role-system-v2 access surfaces that the
// legacy GroupsHandler.PutTenancy + group-membership endpoints don't
// cover:
//
//   - a USER's direct instance role (User.instanceRole)
//   - a GROUP's instance role (the role half of group tenancy, restated
//     in the v2 vocabulary so the UI has one obvious endpoint)
//   - a PROJECT's access list (ProjectGrant rows: user|group + optional
//     per-project role override)
//
// All mutations require user:write (instance admin) — deciding who can
// see/act on what is an admin action. Every mutation invalidates the
// affected principals' tokens so the new access takes effect on the next
// request instead of waiting for token expiry.
//
// Every mutation here is also audited. These endpoints are the ones that
// decide WHO CAN DO WHAT, so "who granted this person admin on this
// project, and when" has to be answerable after the fact — it's the first
// question asked during an incident review, and slog lines age out with
// the pod. Audit is optional (nil-safe) so stripped-down wiring and tests
// don't need to construct one.
type GrantsHandler struct {
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
	// Kube + Namespace let ListGrants 404 an unknown project. Optional.
	Kube      *kube.Client
	Namespace string
}

// auditGrant writes one grant-surface audit row. Severity is "warn" for
// every mutation on this handler — matching RolesHandler, which treats
// authorization changes as inherently notable rather than routine.
func (h *GrantsHandler) auditGrant(ctx context.Context, action, resource, message string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   action,
		Resource: resource,
		Message:  message,
	})
}

func (h *GrantsHandler) Mount(r chi.Router) {
	// Instance role on a principal.
	r.Put("/api/users/{userId}/instance-role", h.SetUserInstanceRole)
	r.Get("/api/users/{userId}/access", h.GetUserAccess)
	r.Put("/api/groups/{id}/instance-role", h.SetGroupInstanceRole)
	// Per-project access list.
	r.Get("/api/projects/{project}/grants", h.ListGrants)
	r.Post("/api/projects/{project}/grants", h.AddGrant)
	r.Delete("/api/projects/{project}/grants/{grantId}", h.RemoveGrant)
}

func grantsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// roleForAudit renders a role for the audit message. The empty role is
// meaningful on both surfaces — "cleared" on an instance role, "inherit"
// on a project grant — and logging a bare "" would read as a missing
// field rather than a deliberate value.
func roleForAudit(role string) string {
	if role == "" {
		return "(none/inherit)"
	}
	return role
}

// limitForAudit renders the environment limit a grant request asked for.
func limitForAudit(envs *[]string) string {
	switch {
	case envs == nil:
		return "environment limit unchanged"
	case len(*envs) == 0:
		return "every environment"
	}
	return "environments " + strings.Join(*envs, ", ")
}

// granteeForAudit names whichever principal a project grant points at.
// Exactly one of the two is set (the handler rejects both/neither), so
// this never has to disambiguate.
func granteeForAudit(userID, groupID string) string {
	switch {
	case userID != "":
		return "user id=" + userID
	case groupID != "":
		return "group id=" + groupID
	default:
		// Only reachable if RemoveGrant's pre-delete lookup failed; the
		// deletion still happened and must still be recorded.
		return "unknown principal"
	}
}

// validInstanceRole accepts the three v2 roles plus "" (clear).
func validInstanceRole(s db.InstanceRole) bool {
	switch s {
	case db.InstanceRoleAdmin, db.InstanceRoleEditor, db.InstanceRoleViewer, "":
		return true
	}
	return false
}

// validProjectRole accepts the three v2 roles plus "" (inherit).
func validProjectRole(s db.ProjectRole) bool {
	switch s {
	case db.ProjectRoleAdmin, db.ProjectRoleEditor, db.ProjectRoleViewer, "":
		return true
	}
	return false
}

type setInstanceRoleBody struct {
	Role db.InstanceRole `json:"role"`
}

// SetUserInstanceRole sets a user's direct instance role (admin/editor/
// viewer, or "" to clear). PUT /api/users/{userId}/instance-role.
func (h *GrantsHandler) SetUserInstanceRole(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var body setInstanceRoleBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if !validInstanceRole(body.Role) {
		writeErr(w, http.StatusBadRequest, "invalid role (want admin|editor|viewer or empty)")
		return
	}
	userID := chi.URLParam(r, "userId")
	if !requireGrant(w, r, userID, instanceRolePerms(body.Role)) || !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	if err := h.DB.SetUserInstanceRole(ctx, userID, body.Role); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found")
			return
		}
		h.Logger.Error("set user instance role", "user", userID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if body.Role != "" {
		if _, err := h.DB.ClearStalePending(ctx, userID); err != nil {
			h.Logger.Warn("set user role: clear pending", "user", userID, "err", err)
		}
	}
	// Role change → reissue the user's tokens with the new perm set.
	if err := h.DB.InvalidateUserTokens(ctx, userID, "user.instance-role.update", time.Now()); err != nil {
		h.Logger.Warn("set user role: invalidate tokens", "user", userID, "err", err)
	}
	h.auditGrant(ctx, "user.instance-role.update", "user",
		fmt.Sprintf("set instance role of user id=%s to %q", userID, roleForAudit(string(body.Role))))
	w.WriteHeader(http.StatusNoContent)
}

// accessSource names where a piece of a user's access comes from: the
// user row itself ("direct") or one of their groups ("group").
type accessSource struct {
	Via       string `json:"via"`
	GroupID   string `json:"groupId,omitempty"`
	GroupName string `json:"groupName,omitempty"`
}

type instanceRoleSource struct {
	accessSource
	Role db.InstanceRole `json:"role"`
}

type projectGrantSource struct {
	accessSource
	// Role is what this grant confers on its own; RoleOverride is "" when
	// the grant inherits the user's instance role.
	Role         db.ProjectRole `json:"role"`
	RoleOverride db.ProjectRole `json:"roleOverride"`
	// Environments the grant is limited to; empty is every environment.
	Environments []string `json:"environments,omitempty"`
}

type projectAccess struct {
	Project string `json:"project"`
	// Role covers every environment; "" when the user reaches the project
	// only through the Limited roles.
	Role    db.ProjectRole         `json:"role"`
	Limited []db.ProjectMembership `json:"limited,omitempty"`
	Sources []projectGrantSource   `json:"sources"`
}

type userAccessResponse struct {
	UserID              string               `json:"userId"`
	Username            string               `json:"username"`
	InstanceRole        db.InstanceRole      `json:"instanceRole"`
	InstanceRoleSources []instanceRoleSource `json:"instanceRoleSources"`
	Groups              []db.UserAccessGroup `json:"groups"`
	AllProjects         bool                 `json:"allProjects"`
	Projects            []projectAccess      `json:"projects"`
	Pending             bool                 `json:"pending"`
}

// GetUserAccess reports what a user can see and do, and why.
// GET /api/users/{userId}/access.
//
// Effective values come from db.UserAccess.Tenancy() and
// auth.ProjectRoleFor / auth.IsPending — the same functions the request
// authorizer uses — so this view can't drift from what is enforced.
func (h *GrantsHandler) GetUserAccess(w http.ResponseWriter, r *http.Request) {
	if !requireUserListRead(w, r) {
		return
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	userID := chi.URLParam(r, "userId")
	u, err := h.DB.FindUserByID(ctx, userID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "user not found")
			return
		}
		h.Logger.Error("user access: find user", "user", userID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	access, err := h.DB.ListUserAccess(ctx, userID)
	if err != nil {
		h.Logger.Error("user access: list", "user", userID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	tenancy := access.Tenancy()

	out := userAccessResponse{
		UserID:              u.ID,
		Username:            u.Username,
		InstanceRole:        tenancy.InstanceRole,
		InstanceRoleSources: []instanceRoleSource{},
		Groups:              access.Groups,
		AllProjects:         tenancy.InstanceRole == db.InstanceRoleAdmin,
		Projects:            []projectAccess{},
		Pending:             auth.IsPending(tenancy),
	}
	if access.DirectInstanceRole != "" {
		out.InstanceRoleSources = append(out.InstanceRoleSources, instanceRoleSource{
			accessSource: accessSource{Via: "direct"}, Role: access.DirectInstanceRole,
		})
	}
	for _, g := range access.Groups {
		if g.InstanceRole == "" {
			continue
		}
		out.InstanceRoleSources = append(out.InstanceRoleSources, instanceRoleSource{
			accessSource: accessSource{Via: "group", GroupID: g.ID, GroupName: g.Name}, Role: g.InstanceRole,
		})
	}

	// Grants outlive projects deleted before delete reclaimed them; list
	// only projects that still exist. A failed lookup shows everything
	// rather than hiding real access.
	var exists map[string]bool
	if h.Kube != nil {
		if projects, err := h.Kube.ListKusoProjects(ctx, h.Namespace); err != nil {
			h.Logger.Warn("user access: list projects", "err", err)
		} else {
			exists = make(map[string]bool, len(projects))
			for _, p := range projects {
				exists[p.Name] = true
			}
		}
	}

	byProject := map[string]int{}
	for _, m := range tenancy.ProjectMemberships {
		if exists != nil && !exists[m.Project] {
			continue
		}
		if i, ok := byProject[m.Project]; ok {
			out.Projects[i].Limited = append(out.Projects[i].Limited, m)
			continue
		}
		byProject[m.Project] = len(out.Projects)
		out.Projects = append(out.Projects, projectAccess{
			Project: m.Project,
			Role:    auth.ProjectRoleFor(tenancy, m.Project),
			Sources: []projectGrantSource{},
		})
		if len(m.Environments) > 0 {
			out.Projects[len(out.Projects)-1].Limited = []db.ProjectMembership{m}
		}
	}
	for _, g := range access.Grants {
		i, ok := byProject[g.Project]
		if !ok {
			continue
		}
		src := accessSource{Via: "direct"}
		if g.GroupID != "" {
			src = accessSource{Via: "group", GroupID: g.GroupID, GroupName: g.GroupName}
		}
		out.Projects[i].Sources = append(out.Projects[i].Sources, projectGrantSource{
			accessSource: src, Role: access.GrantRole(g), RoleOverride: g.RoleOverride, Environments: g.Environments,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// SetGroupInstanceRole sets a group's instance role, preserving the
// group's existing project memberships (legacy JSON, no longer read by
// the resolver but kept intact). PUT /api/groups/{id}/instance-role.
func (h *GrantsHandler) SetGroupInstanceRole(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var body setInstanceRoleBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if !validInstanceRole(body.Role) {
		writeErr(w, http.StatusBadRequest, "invalid role (want admin|editor|viewer or empty)")
		return
	}
	groupID := chi.URLParam(r, "id")
	if !requireGrant(w, r, "", instanceRolePerms(body.Role)) || !requireGrantOverGroup(w, r, h.DB, groupID) {
		return
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	// Preserve existing memberships; only swap the instance role.
	cur, err := h.DB.GetGroupTenancy(ctx, groupID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "group not found")
			return
		}
		h.Logger.Error("get group tenancy", "group", groupID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	cur.InstanceRole = body.Role
	if err := h.DB.SetGroupTenancy(ctx, groupID, *cur); err != nil {
		h.Logger.Error("set group instance role", "group", groupID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if n, err := h.DB.InvalidateUsersByGroup(ctx, groupID, "group.instance-role.update", actingUserID(r)); err != nil {
		h.Logger.Warn("set group role: invalidate tokens", "group", groupID, "err", err)
	} else if n > 0 {
		h.Logger.Info("set group role: invalidated tokens", "group", groupID, "users", n)
	}
	h.auditGrant(ctx, "group.instance-role.update", "group",
		fmt.Sprintf("set instance role of group id=%s to %q", groupID, roleForAudit(string(body.Role))))
	w.WriteHeader(http.StatusNoContent)
}

// ListGrants returns a project's access list (users + groups).
// GET /api/projects/{project}/grants.
func (h *GrantsHandler) ListGrants(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	if !requireParent(ctx, w, h.Kube, h.Namespace, chi.URLParam(r, "project"), "") {
		return
	}
	grants, err := h.DB.ListProjectGrants(ctx, chi.URLParam(r, "project"))
	if err != nil {
		h.Logger.Error("list project grants", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if grants == nil {
		grants = []db.ProjectGrant{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

type addGrantBody struct {
	UserID  string         `json:"userId,omitempty"`
	GroupID string         `json:"groupId,omitempty"`
	Role    db.ProjectRole `json:"role,omitempty"` // "" = inherit instance role
	// Environments limits the grant. Absent keeps the limit an existing
	// grant has; an empty list lifts it.
	Environments *[]string `json:"environments,omitempty"`
}

// AddGrant upserts a project grant for a user XOR a group, with an
// optional role override. POST /api/projects/{project}/grants.
func (h *GrantsHandler) AddGrant(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	var body addGrantBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if (body.UserID == "") == (body.GroupID == "") {
		writeErr(w, http.StatusBadRequest, "exactly one of userId / groupId required")
		return
	}
	if !validProjectRole(body.Role) {
		writeErr(w, http.StatusBadRequest, "invalid role (want admin|editor|viewer or empty to inherit)")
		return
	}
	if body.Environments != nil {
		envs, err := auth.GrantEnvironmentNames(*body.Environments)
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		body.Environments = &envs
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !h.requireProjectGrant(w, r, project, body.UserID, body.Role) {
		return
	}
	id, err := h.DB.SetProjectGrant(ctx, project, body.UserID, body.GroupID, body.Role, body.Environments)
	if err != nil {
		h.Logger.Error("add project grant", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.invalidateGrantee(ctx, body.UserID, body.GroupID, "project.grant.add", actingUserID(r))
	h.auditGrant(ctx, "project.grant.add", "project",
		fmt.Sprintf("granted %s access to project %q with role %q, %s (grant id=%s)",
			granteeForAudit(body.UserID, body.GroupID), project, roleForAudit(string(body.Role)), limitForAudit(body.Environments), id))
	resp := map[string]any{"id": id}
	if body.Environments != nil {
		resp["environments"] = *body.Environments
	}
	writeJSON(w, http.StatusOK, resp)
}

// requireProjectGrant applies the delegation rule on one project: a
// non-admin may grant at most its own effective role there. An inherit
// ("") grant resolves to the grantee's instance role, which for anyone
// not already an instance admin is at most editor.
func (h *GrantsHandler) requireProjectGrant(w http.ResponseWriter, r *http.Request, project, targetUserID string, role db.ProjectRole) bool {
	if role == "" {
		role = db.ProjectRoleEditor
	}
	var callerPerms []string
	if claims, ok := auth.ClaimsFromContext(r.Context()); ok && !auth.Has(claims.Permissions, auth.PermSettingsAdmin) {
		tenancy, err := h.DB.ListUserTenancyCached(r.Context(), claims.UserID)
		if err != nil {
			return writeGrantErr(w, err)
		}
		callerPerms = auth.PermsForProjectRole(auth.ProjectRoleFor(tenancy, project))
	}
	return writeGrantErr(w, checkGrant(r, targetUserID, callerPerms, auth.PermsForProjectRole(role)))
}

// RemoveGrant deletes a grant by id.
// DELETE /api/projects/{project}/grants/{grantId}.
func (h *GrantsHandler) RemoveGrant(w http.ResponseWriter, r *http.Request) {
	if !requireUserWrite(w, r) {
		return
	}
	ctx, cancel := grantsCtx(r)
	defer cancel()
	// Capture the grantee before deletion so we can invalidate their
	// tokens (the lost access must take effect immediately).
	grantID := chi.URLParam(r, "grantId")
	project := chi.URLParam(r, "project")
	var userID, groupID string
	if grants, err := h.DB.ListProjectGrants(ctx, project); err == nil {
		for _, g := range grants {
			if g.ID == grantID {
				userID, groupID = g.UserID, g.GroupID
				break
			}
		}
	}
	if userID != "" && !requireGrantOverUser(w, r, h.DB, userID) {
		return
	}
	if groupID != "" && !requireGrantOverGroup(w, r, h.DB, groupID) {
		return
	}
	if err := h.DB.RemoveProjectGrant(ctx, project, grantID); err != nil {
		if errors.Is(err, db.ErrNotFound) {
			writeErr(w, http.StatusNotFound, "grant not found")
			return
		}
		h.Logger.Error("remove project grant", "grant", grantID, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.invalidateGrantee(ctx, userID, groupID, "project.grant.remove", actingUserID(r))
	h.auditGrant(ctx, "project.grant.remove", "project",
		fmt.Sprintf("revoked %s access to project %q (grant id=%s)",
			granteeForAudit(userID, groupID), project, grantID))
	w.WriteHeader(http.StatusNoContent)
}

// invalidateGrantee bumps token watermarks for whichever principal a
// grant change touched, so the access change is immediate. actingUser
// is spared the group-path invalidation so an admin granting a group
// they're in access to a project doesn't log themselves out (their own
// project access re-resolves fresh per-request). The user-path is a
// single explicit principal, so it's left as-is — if an admin changes a
// grant targeting their OWN user, the reissue-on-next-login is expected.
func (h *GrantsHandler) invalidateGrantee(ctx context.Context, userID, groupID, reason, actingUser string) {
	if userID != "" {
		if err := h.DB.InvalidateUserTokens(ctx, userID, reason, time.Now()); err != nil {
			h.Logger.Warn("grant change: invalidate user tokens", "user", userID, "err", err)
		}
		return
	}
	if groupID != "" {
		if _, err := h.DB.InvalidateUsersByGroup(ctx, groupID, reason, actingUser); err != nil {
			h.Logger.Warn("grant change: invalidate group tokens", "group", groupID, "err", err)
		}
	}
}
