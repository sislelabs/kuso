package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/staged"
)

// serviceSlugRE is a service name as it appears in a URL.
var serviceSlugRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type stagedChangeOut struct {
	Service   string          `json:"service"`
	UserID    string          `json:"userId"`
	Username  string          `json:"username"`
	Mine      bool            `json:"mine"`
	Data      json.RawMessage `json:"data"`
	UpdatedAt string          `json:"updatedAt"`
}

// ListStagedChanges: GET /api/projects/{project}/staged. Every author's
// staged edits, so a teammate's half-done change is visible. Editors and
// up; a caller who may not read variable values sees a teammate's
// variable names without their values.
func (h *ProjectsHandler) ListStagedChanges(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	claims, _ := auth.ClaimsFromContext(ctx)
	rows, err := h.DB.ListStagedChanges(ctx, project)
	if err != nil {
		h.Logger.Error("list staged changes", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// Editors see variable values masked everywhere else; a teammate's
	// staged values (and the deployed values beside them) are no different.
	canRead := callerCanReadSecrets(ctx, h.DB, project)
	out := make([]stagedChangeOut, 0, len(rows))
	for _, c := range rows {
		mine := claims != nil && c.UserID == claims.UserID
		data := c.Data
		if !mine && !canRead {
			var d staged.Data
			if err := json.Unmarshal(c.Data, &d); err != nil {
				continue
			}
			if data, err = json.Marshal(staged.Redact(d)); err != nil {
				continue
			}
		}
		out = append(out, stagedChangeOut{
			Service: c.Service, UserID: c.UserID, Username: c.Username, Mine: mine,
			Data: data, UpdatedAt: c.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z07:00"),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"changes": out})
}

// PutStagedChange: PUT /api/projects/{project}/staged/{service}. Replaces
// the caller's own staged edits to one service; an empty body clears them.
// Secret values are blanked before they're stored (staged.Sanitize).
func (h *ProjectsHandler) PutStagedChange(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if !serviceSlugRE.MatchString(service) {
		writeErr(w, http.StatusBadRequest, "invalid service name")
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok || claims.UserID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, staged.MaxBytes+1))
	if err != nil {
		writeErr(w, http.StatusRequestEntityTooLarge, "staged changes too large")
		return
	}
	data, err := staged.Sanitize(raw)
	if err != nil {
		if errors.Is(err, staged.ErrInvalid) {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if data.Empty() {
		if err := h.DB.DeleteStagedChanges(ctx, project, service, claims.UserID); err != nil {
			h.Logger.Error("clear staged changes", "project", project, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	stored, err := json.Marshal(data)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if err := h.DB.PutStagedChange(ctx, db.StagedChange{
		Project: project, Service: service, UserID: claims.UserID, Username: claims.Username, Data: stored,
	}); err != nil {
		h.Logger.Error("put staged change", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": json.RawMessage(stored)})
}

// DeleteStagedChanges: DELETE /api/projects/{project}/staged[/{service}].
// Drops the caller's own staged edits; a teammate's stay theirs.
func (h *ProjectsHandler) DeleteStagedChanges(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	if service != "" && !serviceSlugRE.MatchString(service) {
		writeErr(w, http.StatusBadRequest, "invalid service name")
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	claims, ok := auth.ClaimsFromContext(ctx)
	if !ok || claims.UserID == "" {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := h.DB.DeleteStagedChanges(ctx, project, service, claims.UserID); err != nil {
		h.Logger.Error("delete staged changes", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
