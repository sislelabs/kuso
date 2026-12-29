package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
)

// HardenAddonRoleRequest is the body of POST .../addons/{a}/harden-role.
type HardenAddonRoleRequest struct {
	DryRun bool `json:"dryRun,omitempty"`
	Undo   bool `json:"undo,omitempty"`
	// Confirm echoes the addon name unless DryRun.
	Confirm string `json:"confirm,omitempty"`
}

// HardenRole takes the superuser from an older Postgres addon's app role, or
// gives it back. Instance admin only: undo hands out a shell in the pod.
func (h *AddonsHandler) HardenRole(w http.ResponseWriter, r *http.Request) {
	project, name := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	if !requireAdmin(w, r) {
		return
	}
	var req HardenAddonRoleRequest
	if err := decodeStrict(r.Body, &req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if !req.DryRun && req.Confirm != name {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("set confirm to %q; see what changes first with dryRun", name))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Minute)
	defer cancel()
	res, err := h.Svc.HardenRole(ctx, project, name, addons.HardenRoleOptions{DryRun: req.DryRun, Undo: req.Undo})
	if h.Audit != nil && !req.DryRun && (err != nil || res.Changed) {
		msg := "app role made a plain one"
		if req.Undo {
			msg = "app role made a superuser again"
		}
		if err != nil {
			msg += ", failed: " + err.Error()
		}
		h.Audit.Log(context.WithoutCancel(ctx), audit.Entry{User: auditUser(ctx), Severity: "critical", Action: "addon.harden_role",
			Pipeline: project, App: name, Resource: "kusoaddon", Message: msg})
	}
	if err != nil {
		h.fail(w, "harden addon role", err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
