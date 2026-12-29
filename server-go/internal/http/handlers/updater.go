package handlers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/kube"
	"kuso/server/internal/platformdrift"
	"kuso/server/internal/updater"
	"kuso/server/internal/version"
)

// UpdaterHandler exposes the self-update endpoints. Read endpoints
// are open to any authenticated user — anyone can see "an update is
// available." Write (Start) is gated by perms in the router; we
// don't bake that into the handler so the gating is visible at the
// route table.
type UpdaterHandler struct {
	Svc    *updater.Service
	Audit  *audit.Service
	Logger *slog.Logger
	// Kube and Namespace are read by Resolve.
	Kube      *kube.Client
	Namespace string
}

func (h *UpdaterHandler) Mount(r chi.Router) {
	r.Get("/api/system/version", h.GetVersion)
	r.Post("/api/system/version/refresh", h.RefreshVersion)
	r.Post("/api/system/update", h.StartUpdate)
	r.Get("/api/system/update/status", h.GetStatus)
	r.Post("/api/system/update/resolve", h.Resolve)
}

// GetVersion returns the cached state. We don't synchronously poll
// GH on every request — the background ticker keeps state fresh, and
// the UI can render a "last checked Xm ago" indicator with whatever
// it gets.
func (h *UpdaterHandler) GetVersion(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		// Update checks are off (KUSO_UPDATER_DISABLED), but the running
		// version is still known; the settings landing reads it from here.
		writeJSON(w, http.StatusOK, map[string]any{
			"current":        version.Version(),
			"needsUpdate":    false,
			"canAutoUpgrade": false,
			"checksDisabled": true,
			"blockedReason":  "Update checks are turned off on this server.",
		})
		return
	}
	writeJSON(w, http.StatusOK, h.Svc.FreshState(r.Context()))
}

// RefreshVersion forces a synchronous GH poll and returns the
// fresh State. The "Check for updates" button on the Updates page
// hits this so the user gets immediate feedback instead of waiting
// for the 6h background ticker. Bounded at 15s so a slow upstream
// (or a kuso-server pod under load) returns 504-ish quickly rather
// than blocking the UI.
func (h *UpdaterHandler) RefreshVersion(w http.ResponseWriter, r *http.Request) {
	// Forces an outbound GitHub poll; only callers who can act on the
	// answer (StartUpdate's perm) may trigger it.
	if !requirePerm(w, r, auth.PermSystemUpdate) {
		return
	}
	if h.Svc == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, h.Svc.Refresh(ctx))
}

// StartUpdate kicks the kube Job. Returns 202 immediately —
// completion is observable via GetStatus. Failures here are
// pre-flight (manifest missing, breaking change, etc); the actual
// rollout failures land in the status ConfigMap.
//
// Body (optional): {"version":"vX.Y.Z"} pins the upgrade to a
// specific tag — useful for re-running the same release, rolling
// back, or applying a hotfix that's not yet "latest". An empty body
// (or no version field) defaults to the cached "latest" path.
func (h *UpdaterHandler) StartUpdate(w http.ResponseWriter, r *http.Request) {
	// Triggers a cluster-scoped kube Job under the kuso-server SA,
	// which has ClusterRole-level permissions. Without this gate any
	// authenticated user (Viewer, Deployer, etc.) could initiate an
	// upgrade — effectively a privilege escalation to cluster-admin
	// via a single POST. Gate on the dedicated system:update perm
	// rather than settings:admin so the surface is greppable + can
	// be granted to release-bot accounts without admin-ing them.
	if !requirePerm(w, r, auth.PermSystemUpdate) {
		return
	}
	if h.Svc == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	var body struct {
		Version string `json:"version"`
		// AllowUnverified accepts a release whose release.json lacks
		// asset sha256s / an updater digest (see updater.UpdateOptions).
		AllowUnverified bool `json:"allowUnverified"`
		// AllowDowngrade lets a pinned older version through; admin only,
		// since system:update alone may be a release bot.
		AllowDowngrade bool `json:"allowDowngrade"`
	}
	// An empty body means "latest"; unknown fields are tolerated. A body
	// that is present but malformed is a 400: decoding only when
	// ContentLength > 0 and ignoring the error turned a chunked or broken
	// "roll back to vX" request into "update to latest".
	if r.Body != nil {
		if err := decodeStrict(r.Body, &body); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
			return
		}
	}
	if body.AllowDowngrade && !requirePerm(w, r, auth.PermSettingsAdmin) {
		return
	}
	target := strings.TrimSpace(body.Version)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	jobName, err := h.Svc.StartUpdateWith(ctx, target, updater.UpdateOptions{
		AllowUnverified: body.AllowUnverified,
		AllowDowngrade:  body.AllowDowngrade,
	})
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	shown := target
	if shown == "" {
		shown = "latest"
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "critical",
		Action:   "system.update",
		Resource: "kuso",
		Message:  "update to " + shown + " started (job " + jobName + ")" + unverifiedNote(body.AllowUnverified) + downgradeNote(body.AllowDowngrade),
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"job": jobName})
}

func (h *UpdaterHandler) GetStatus(w http.ResponseWriter, r *http.Request) {
	if h.Svc == nil {
		writeErr(w, http.StatusServiceUnavailable, "updater unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	st, ok := h.Svc.Status(ctx)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"phase": ""})
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// Resolve answers a conflict between a local edit and the release, or a
// platform update that failed. It takes effect within seconds, without
// another update.
func (h *UpdaterHandler) Resolve(w http.ResponseWriter, r *http.Request) {
	if !requirePerm(w, r, auth.PermSystemUpdate) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "kube client unavailable")
		return
	}
	var body struct {
		Object string               `json:"object"`
		Answer platformdrift.Answer `json:"answer"`
	}
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err := platformdrift.Resolve(ctx, h.Kube, h.Namespace, strings.TrimSpace(body.Object), body.Answer, auditUser(ctx))
	switch {
	case errors.Is(err, platformdrift.ErrBadAnswer):
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	case errors.Is(err, platformdrift.ErrUnknownObject):
		writeErr(w, http.StatusNotFound, err.Error())
		return
	case errors.Is(err, platformdrift.ErrNothingToDo):
		writeErr(w, http.StatusConflict, err.Error())
		return
	case err != nil:
		h.Logger.Error("resolve platform object", "object", body.Object, "err", err)
		writeErr(w, http.StatusInternalServerError, "couldn't record the answer: "+err.Error())
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "warn",
		Action:   "system.update.resolve",
		Resource: "kuso",
		Message:  string(body.Answer) + " for " + body.Object,
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"object": body.Object, "answer": string(body.Answer)})
}

func unverifiedNote(allow bool) string {
	if allow {
		return " with --allow-unverified"
	}
	return ""
}

func downgradeNote(allow bool) string {
	if allow {
		return " with --allow-downgrade"
	}
	return ""
}
