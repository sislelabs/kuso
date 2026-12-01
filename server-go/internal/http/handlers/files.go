package handlers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// maxFileBody is the largest PUT .../files body: one file's content, JSON
// escaped.
const maxFileBody = 512 << 10

// GET /api/projects/{project}/services/{service}/files
// Contents are masked for callers who can't read secrets.
func (h *ProjectsHandler) ListFiles(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListFiles(ctx, project, chi.URLParam(r, "service"))
	if err != nil {
		h.fail(w, "list files", err)
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, project) {
		for i := range out {
			if out[i].Content != "" {
				out[i].Content = envMaskSentinel
			}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out})
}

// PUT /api/projects/{project}/services/{service}/files
// Body: {path, content | secretKey, mode?}. Adds the file or replaces the
// one at path. Project admins only: a mounted file can be code.
func (h *ProjectsHandler) SetFile(w http.ResponseWriter, r *http.Request) {
	var body kube.KusoFile
	if err := json.NewDecoder(io.LimitReader(r.Body, maxFileBody)).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: invalid JSON body (a file's content can be 64 KiB)")
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, []string{projects.ExecFieldFiles}) {
		return
	}
	if err := h.Svc.SetFile(ctx, project, service, body); err != nil {
		h.fail(w, "set file", err)
		return
	}
	from := "content"
	if body.SecretKey != "" {
		from = "secret " + body.SecretKey
	}
	h.auditEnvAccess(r, "service.file.set", project, service, fmt.Sprintf("file %s of %s/%s mounted from %s", body.Path, project, service, from))
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/projects/{project}/services/{service}/files?path=/etc/app.conf
func (h *ProjectsHandler) DeleteFile(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project, service, path := chi.URLParam(r, "project"), chi.URLParam(r, "service"), r.URL.Query().Get("path")
	if path == "" {
		writeErr(w, http.StatusBadRequest, "path is required")
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// Without it the image's own file is back, which is other code too.
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, []string{projects.ExecFieldFiles}) {
		return
	}
	if err := h.Svc.DeleteFile(ctx, project, service, path); err != nil {
		h.fail(w, "delete file", err)
		return
	}
	h.auditEnvAccess(r, "service.file.delete", project, service, fmt.Sprintf("file %s of %s/%s removed", path, project, service))
	w.WriteHeader(http.StatusNoContent)
}
