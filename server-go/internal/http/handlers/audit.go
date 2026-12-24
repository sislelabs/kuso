package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// AuditHandler exposes the /api/audit endpoints.
type AuditHandler struct {
	Svc    *audit.Service
	DB     *db.DB
	Logger *slog.Logger
	// Kube + Namespace scope ListForApp to the live service's lifetime.
	// Optional.
	Kube      *kube.Client
	Namespace string
}

// Mount registers the routes onto the bearer-protected router.
func (h *AuditHandler) Mount(r chi.Router) {
	r.Get("/api/audit", h.List)
	r.Get("/api/audit/app/{pipeline}/{phase}/{app}", h.ListForApp)
	r.Get("/api/audit/verify", h.Verify)
}

// verifyTimeout bounds one chain walk; the routine chain can hold the
// full 200k-row cap.
const verifyTimeout = 2 * time.Minute

// Verify walks the audit hash chains (admin-only, like the instance-wide
// list). ?chain=&seq=&hash= additionally checks one published
// audit.checkpoint. A broken chain is still 200: the report is the answer.
func (h *AuditHandler) Verify(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	q := r.URL.Query()
	opts := audit.VerifyOptions{Chain: q.Get("chain"), Hash: q.Get("hash")}
	if v := q.Get("seq"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "seq must be an integer")
			return
		}
		opts.Seq = n
	}
	ctx, cancel := context.WithTimeout(r.Context(), verifyTimeout)
	defer cancel()
	rep, err := h.Svc.Verify(ctx, opts)
	if errors.Is(err, audit.ErrBadCheckpoint) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err != nil {
		h.Logger.Error("verify audit", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

func auditCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// List splits on ?project=. With it, project Viewer is enough — a
// teammate should be able to see audit rows for projects they can
// already deploy to. Without it, the call asks for the cross-project
// (instance-wide) view, which stays admin-only.
//
// Pagination is keyset on id: ?limit=N (clamped 1–1000, default 100)
// plus ?after=<id> to fetch rows older than that id — both scopes
// support it. Truncation signal (agent-use W4): when the page was cut
// (older rows exist), the response carries
//
//	X-Kuso-Truncated: true
//	X-Kuso-Next-After: <id of the oldest returned row>
//
// pass that id as ?after= for the next page. The JSON envelope shape
// ({"audit","count","limit"}) is wire-stable and unchanged.
func (h *AuditHandler) List(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	project := r.URL.Query().Get("project")
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	ctx, cancel := auditCtx(r)
	defer cancel()

	if project == "" {
		if !requireAdmin(w, r) {
			return
		}
	} else {
		if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
			return
		}
	}

	var (
		rows  []audit.Entry
		count int
		more  bool
		err   error
	)
	if project != "" {
		// Instance admins keep the full history; everyone else only
		// sees rows from the current project's lifetime.
		var born time.Time
		if !isInstanceAdmin(ctx) {
			born = projectBornAt(ctx, h.Kube, h.Namespace, project)
		}
		rows, count, more, err = h.Svc.GetForProjectSince(ctx, project, born, after, limit)
	} else {
		rows, count, more, err = h.Svc.Get(ctx, after, limit)
	}
	if err != nil {
		h.Logger.Error("list audit", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if rows == nil {
		rows = []audit.Entry{}
	}
	// A deleted project keeps its rows for instance admins.
	if len(rows) == 0 && project != "" && projectMissing(ctx, h.Kube, h.Namespace, project) {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	if more && len(rows) > 0 {
		setTruncationHeaders(w, headerNextAfter, strconv.FormatInt(rows[len(rows)-1].ID, 10))
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": h.withActors(ctx, rows), "count": count, "limit": effectiveLimit(limit)})
}

// ListForApp gates on Viewer of the {pipeline} project — pipeline is
// the v0.2 project label, so a project member viewing their own
// service's history is a normal flow. Sets the same X-Kuso-Truncated /
// X-Kuso-Next-After headers as List when the page was cut.
func (h *AuditHandler) ListForApp(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	pipeline := chi.URLParam(r, "pipeline")
	ctx, cancel := auditCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, pipeline, db.ProjectRoleViewer) {
		return
	}
	app := chi.URLParam(r, "app")
	// Audit rows are keyed by name; a service re-created under a deleted
	// one's name must not inherit its trail.
	born := serviceBornAt(ctx, h.Kube, h.Namespace, pipeline, app)
	rows, count, more, err := h.Svc.GetForApp(ctx, pipeline, chi.URLParam(r, "phase"), app, born, limit)
	if err != nil {
		h.Logger.Error("list audit for app", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if rows == nil {
		rows = []audit.Entry{}
	}
	// A deleted project keeps its rows for instance admins.
	if len(rows) == 0 && projectMissing(ctx, h.Kube, h.Namespace, pipeline) {
		writeErr(w, http.StatusNotFound, "project not found")
		return
	}
	if more && len(rows) > 0 {
		setTruncationHeaders(w, headerNextAfter, strconv.FormatInt(rows[len(rows)-1].ID, 10))
	}
	writeJSON(w, http.StatusOK, map[string]any{"audit": h.withActors(ctx, rows), "count": count, "limit": effectiveLimit(limit)})
}

// auditListRow is an audit entry with its actor's name and avatar, so a
// teammate who can't list users still sees who did it.
type auditListRow struct {
	audit.Entry
	UserName  string `json:"userName,omitempty"`
	UserImage string `json:"userImage,omitempty"`
}

// withActors joins each row's user to its display name. A failed lookup
// only costs the names: the rows still go out.
func (h *AuditHandler) withActors(ctx context.Context, rows []audit.Entry) []auditListRow {
	out := make([]auditListRow, len(rows))
	refs := make([]string, 0, len(rows))
	seen := map[string]bool{}
	for i, e := range rows {
		out[i].Entry = e
		if e.User != "" && !seen[e.User] {
			seen[e.User] = true
			refs = append(refs, e.User)
		}
	}
	if h.DB == nil || len(refs) == 0 {
		return out
	}
	users, err := h.DB.UserDisplayNames(ctx, refs)
	if err != nil {
		h.Logger.Warn("audit: actor names", "err", err)
		return out
	}
	for i := range out {
		if u, ok := users[out[i].User]; ok {
			out[i].UserName, out[i].UserImage = u.Username, u.Image
		}
	}
	return out
}

func isInstanceAdmin(ctx context.Context) bool {
	c, ok := auth.ClaimsFromContext(ctx)
	return ok && c != nil && auth.Has(c.Permissions, auth.PermSettingsAdmin)
}

// projectBornAt is the project CR's creation time; zero when it can't
// be read (no filter, the pre-fix behaviour).
func projectBornAt(ctx context.Context, kc *kube.Client, homeNS, project string) time.Time {
	if kc == nil || kc.Dynamic == nil {
		return time.Time{}
	}
	u, err := lookupCR(ctx, kc, kube.GVRProjects, homeNS, project)
	if err != nil {
		return time.Time{}
	}
	return u.GetCreationTimestamp().Time
}

func effectiveLimit(in int) int {
	if in <= 0 || in > 1000 {
		return 100
	}
	return in
}
