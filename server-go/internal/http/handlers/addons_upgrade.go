package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/pgupgrade"
)

// Copying a Postgres addon into a new one and switching to it.
//
//	GET  /api/projects/{p}/addons/{a}/upgrade           either addon's name
//	POST /api/projects/{p}/addons/{a}/upgrade           {to, into, variant?, size?, storageSize?, confirmReplace?, skipSnapshot?}
//	POST /api/projects/{p}/addons/{a}/upgrade/switch    {confirm, confirmReplace?, skipSnapshot?}
//	POST /api/projects/{p}/addons/{a}/upgrade/rollback  {confirm}

func (h *AddonsHandler) upgradeView(w http.ResponseWriter, r *http.Request, role db.ProjectRole, run func(ctx context.Context, project, addon string) (*pgupgrade.View, error)) (*pgupgrade.View, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	if !requireProjectAccess(ctx, w, h.DB, project, role) {
		return nil, false
	}
	if h.Upgrade == nil {
		writeErr(w, http.StatusServiceUnavailable, "addon upgrades need a cluster connection")
		return nil, false
	}
	v, err := run(ctx, project, addon)
	if err != nil {
		h.fail(w, "addon upgrade", err)
		return nil, false
	}
	return v, true
}

func (h *AddonsHandler) auditUpgrade(ctx context.Context, project, action, sev string, v *pgupgrade.View) {
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: sev, Action: action, Pipeline: project, App: v.TargetAddon,
			Resource: "kusoaddon", Message: fmt.Sprintf("%s (Postgres %s) → %s (Postgres %s)", v.SourceAddon, v.SourceVersion, v.TargetAddon, v.TargetVersion)})
	}
}

func (h *AddonsHandler) GetUpgrade(w http.ResponseWriter, r *http.Request) {
	if v, ok := h.upgradeView(w, r, db.ProjectRoleViewer, func(ctx context.Context, project, addon string) (*pgupgrade.View, error) {
		return h.Upgrade.Get(ctx, project, addon)
	}); ok {
		writeJSON(w, http.StatusOK, v)
	}
}

func (h *AddonsHandler) StartUpgrade(w http.ResponseWriter, r *http.Request) {
	var req pgupgrade.Request
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if v, ok := h.upgradeView(w, r, db.ProjectRoleEditor, func(ctx context.Context, project, addon string) (*pgupgrade.View, error) {
		return h.Upgrade.Start(ctx, project, addon, req)
	}); ok {
		h.auditUpgrade(r.Context(), chi.URLParam(r, "project"), "addon.upgrade_start", "info", v)
		writeJSON(w, http.StatusCreated, v)
	}
}

// confirmed requires the addon the caller addressed to be repeated: both
// steps disconnect every service using it.
func confirmed(w http.ResponseWriter, r *http.Request, what string) (pgupgrade.Replace, bool) {
	var req struct {
		Confirm string `json:"confirm"`
		pgupgrade.Replace
	}
	addon := chi.URLParam(r, "addon")
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Confirm != addon {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("%s: set \"confirm\":%q to acknowledge", what, addon))
		return req.Replace, false
	}
	return req.Replace, true
}

func (h *AddonsHandler) SwitchUpgrade(w http.ResponseWriter, r *http.Request) {
	replace, ok := confirmed(w, r, "the switch makes the old database read-only, copies it over the new one, and restarts every service using it")
	if !ok {
		return
	}
	if v, ok := h.upgradeView(w, r, db.ProjectRoleEditor, func(ctx context.Context, project, addon string) (*pgupgrade.View, error) {
		return h.Upgrade.Switch(ctx, project, addon, replace)
	}); ok {
		h.auditUpgrade(r.Context(), chi.URLParam(r, "project"), "addon.upgrade_switch", "warn", v)
		writeJSON(w, http.StatusOK, v)
	}
}

func (h *AddonsHandler) RollbackUpgrade(w http.ResponseWriter, r *http.Request) {
	if _, ok := confirmed(w, r, "a rollback puts services back on the old database; what they wrote to the new one since the switch is not copied back"); !ok {
		return
	}
	if v, ok := h.upgradeView(w, r, db.ProjectRoleEditor, func(ctx context.Context, project, addon string) (*pgupgrade.View, error) {
		return h.Upgrade.Rollback(ctx, project, addon)
	}); ok {
		h.auditUpgrade(r.Context(), chi.URLParam(r, "project"), "addon.upgrade_rollback", "warn", v)
		writeJSON(w, http.StatusOK, v)
	}
}
