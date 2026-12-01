package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/db"
)

// ListRetained lists the project's deleted addons whose data was kept.
func (h *AddonsHandler) ListRetained(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	out, err := h.Svc.ListRetained(ctx, project)
	if err != nil {
		h.fail(w, "list retained addons", err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// ReattachAddonRequest brings a deleted addon back over its kept data. The
// settings come from the deletion's own record; kind, version and database
// are for addons deleted before there was one.
type ReattachAddonRequest struct {
	// Confirm must repeat the addon's name.
	Confirm  string `json:"confirm"`
	Kind     string `json:"kind,omitempty"`
	Version  string `json:"version,omitempty"`
	Database string `json:"database,omitempty"`
}

// Reattach exposes old data again, so it takes a project admin, or an
// instance admin where the data can't be tied to this very project.
func (h *AddonsHandler) Reattach(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := addonsCtx(r)
	defer cancel()
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleAdmin) {
		return
	}
	var req ReattachAddonRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Confirm != addon {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("reattaching mounts the kept data of %q again: set \"confirm\":%q to acknowledge", addon, addon))
		return
	}
	out, err := h.Svc.Reattach(ctx, project, addon, addons.ReattachRequest{
		Kind: req.Kind, Version: req.Version, Database: req.Database, Admin: isInstanceAdmin(ctx),
	})
	if errors.Is(err, addons.ErrNeedsAdmin) {
		writeErr(w, http.StatusForbidden, err.Error())
		return
	}
	if err != nil && !(errors.Is(err, addons.ErrEnvRefresh) && out != nil) {
		h.fail(w, "reattach addon", err)
		return
	}
	var warns []string
	if err != nil {
		h.Logger.Warn("reattach addon: env refresh", "project", project, "addon", addon, "err", err)
		warns = append(warns, err.Error())
	}
	setWarning(w, append(warns, h.mountWarnings(ctx, project, addon, out)...))
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "warn", Action: "addon.reattach", Pipeline: project, App: addon, Resource: "kusoaddon",
			Message: fmt.Sprintf("reattached the kept data of %s (%s %s)", out.Name, out.Spec.Kind, out.Spec.Version),
		})
	}
	writeJSON(w, http.StatusCreated, out)
}
