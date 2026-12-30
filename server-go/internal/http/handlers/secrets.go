package handlers

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
)

// SecretsHandler exposes per-service secret routes.
//
// Mutations (Set / Unset) audit-log the *key* but never the value.
// Reads (List) are not logged — they're high-frequency and only
// return key names, which the writer already saw.
type SecretsHandler struct {
	Svc    *secrets.Service
	DB     *db.DB
	Audit  *audit.Service
	Logger *slog.Logger
	// RecordWrite runs a service-wide key write as an undoable change
	// (projects.Service.RecordSecretWrite). nil = not recorded.
	RecordWrite func(ctx context.Context, project, service, key, summary string, write func(context.Context) error) error
}

// recorded runs write, recording it as a revision when it is a
// service-wide key: without one, "undo my last change" skipped the secret
// and took back an older, unrelated change. An env-scoped key has no
// stored earlier value to undo to, so it is written unrecorded.
func (h *SecretsHandler) recorded(ctx context.Context, project, service, env, key, summary string, write func(context.Context) error) error {
	if h.RecordWrite == nil || env != "" {
		return write(ctx)
	}
	return h.RecordWrite(ctx, project, service, key, summary, write)
}

// Mount registers the secret routes onto the given chi router.
func (h *SecretsHandler) Mount(r chi.Router) {
	r.Get("/api/projects/{project}/services/{service}/secrets", h.List)
	r.Post("/api/projects/{project}/services/{service}/secrets", h.Set)
	r.Post("/api/projects/{project}/services/{service}/secrets/generate", h.Generate)
	r.Delete("/api/projects/{project}/services/{service}/secrets/{key}", h.Unset)
}

func secretsCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 5*time.Second)
}

// List returns the keys of the scoped Secret. Values are NEVER returned —
// only key listings.
func (h *SecretsHandler) List(w http.ResponseWriter, r *http.Request) {
	env := r.URL.Query().Get("env")
	ctx, cancel := secretsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), func(ctx context.Context) ([]string, error) {
		return h.Svc.ScopeTargets(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), env, "")
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	keys, err := h.Svc.ListKeys(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), env)
	if err != nil {
		h.fail(w, "list secrets", err)
		return
	}
	if keys == nil {
		keys = []string{}
	}
	envOut := any(env)
	if env == "" {
		envOut = nil
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys, "env": envOut})
}

// setSecretRequest is the body of POST .../secrets.
type setSecretRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Env   string `json:"env,omitempty"`
	// Force=true bypasses the shadow check that warns when this
	// service-scoped value would override a project-shared value of
	// the same key. The override itself is usually intentional, but
	// requiring the user to opt in prevents accidentally diverging
	// values. CLI maps this to --force.
	Force bool `json:"force,omitempty"`
}

// Set upserts a single (key, value) into the scoped Secret. The key is
// required; value may be empty (legitimate use case: "I want this key
// present but blank").
func (h *SecretsHandler) Set(w http.ResponseWriter, r *http.Request) {
	var req setSecretRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := secretsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, chi.URLParam(r, "project"), func(ctx context.Context) ([]string, error) {
		return h.Svc.ScopeTargets(ctx, chi.URLParam(r, "project"), chi.URLParam(r, "service"), req.Env, req.Key)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, chi.URLParam(r, "project"), db.ProjectRoleEditor) {
		return
	}
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	// The Secret is mounted with envFrom, so its keys are env vars.
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, projects.ExecSecretValueFields(req.Key, req.Value)) {
		return
	}
	if err := h.recorded(ctx, project, service, req.Env, req.Key, "secret set "+req.Key, func(ctx context.Context) error {
		return h.Svc.SetKeyOpts(ctx, project, service, req.Env, req.Key, req.Value, secrets.SetOptions{Force: req.Force})
	}); err != nil {
		h.fail(w, "set secret", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "secret.set",
			Pipeline: project,
			App:      service,
			Resource: "secret",
			Message:  fmt.Sprintf("set key=%q env=%q (value redacted)", req.Key, req.Env),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// generateSecretRequest is the body of POST .../secrets/generate.
type generateSecretRequest struct {
	Key string `json:"key"`
	Env string `json:"env,omitempty"`
	// Format is hex (default), base64, alnum or uuid; Length is in
	// characters (default 32, ignored for uuid).
	Format string `json:"format,omitempty"`
	Length int    `json:"length,omitempty"`
	// IfMissing leaves a key that already exists alone.
	IfMissing bool `json:"ifMissing,omitempty"`
	Force     bool `json:"force,omitempty"`
}

// generateSecretResponse never carries the value.
type generateSecretResponse struct {
	Key         string `json:"key"`
	Env         string `json:"env,omitempty"`
	Format      string `json:"format"`
	Length      int    `json:"length"`
	Generated   bool   `json:"generated"`
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Generate makes a random value on the server and stores it as a secret,
// so it never passes through the caller (an agent's transcript, a shell's
// history). The answer says only whether it was made and a fingerprint.
func (h *SecretsHandler) Generate(w http.ResponseWriter, r *http.Request) {
	var req generateSecretRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	project, service := chi.URLParam(r, "project"), chi.URLParam(r, "service")
	ctx, cancel := secretsCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, project, func(ctx context.Context) ([]string, error) {
		return h.Svc.ScopeTargets(ctx, project, service, req.Env, req.Key)
	}) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if !envNameRE.MatchString(req.Key) {
		writeErr(w, http.StatusBadRequest, "key must be a variable name: letters, digits and _, not starting with a digit")
		return
	}
	if req.Format == "" {
		req.Format = secrets.FormatHex
	}
	if req.Length == 0 {
		req.Length = secrets.DefaultGenerateLength
	}
	if req.Format == secrets.FormatUUID {
		req.Length = 36
	}
	value, err := secrets.Generate(req.Format, req.Length)
	if err != nil {
		h.fail(w, "generate secret", err)
		return
	}
	out := generateSecretResponse{Key: req.Key, Env: req.Env, Format: req.Format, Length: req.Length}
	if req.IfMissing {
		keys, err := h.Svc.ListKeys(ctx, project, service, req.Env)
		if err != nil {
			h.fail(w, "generate secret", err)
			return
		}
		if slices.Contains(keys, req.Key) {
			writeJSON(w, http.StatusOK, out)
			return
		}
	}
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, projects.ExecSecretValueFields(req.Key, value)) {
		return
	}
	if err := h.recorded(ctx, project, service, req.Env, req.Key, "secret generate "+req.Key, func(ctx context.Context) error {
		return h.Svc.SetKeyOpts(ctx, project, service, req.Env, req.Key, value, secrets.SetOptions{Force: req.Force})
	}); err != nil {
		h.fail(w, "generate secret", err)
		return
	}
	if kind := secrets.GeneratedKind(req.Format, req.Length); kind != "" && req.Env == "" {
		if err := h.Svc.MarkGenerated(ctx, project, service, req.Key, kind); err != nil {
			h.Logger.Warn("mark generated secret", "project", project, "service", service, "key", req.Key, "err", err)
		}
	}
	out.Generated, out.Fingerprint = true, secrets.Fingerprint(value)
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "secret.generate",
			Pipeline: project,
			App:      service,
			Resource: "secret",
			Message:  fmt.Sprintf("generated key=%q env=%q format=%s length=%d %s", req.Key, req.Env, req.Format, req.Length, out.Fingerprint),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// Unset removes a single key from the scoped Secret. Returns 404 when
// the key wasn't present.
func (h *SecretsHandler) Unset(w http.ResponseWriter, r *http.Request) {
	env := r.URL.Query().Get("env")
	ctx, cancel := secretsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service := chi.URLParam(r, "service")
	key := chi.URLParam(r, "key")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if err := h.recorded(ctx, project, service, env, key, "secret unset "+key, func(ctx context.Context) error {
		return h.Svc.UnsetKey(ctx, project, service, env, key)
	}); err != nil {
		h.fail(w, "unset secret", err)
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "secret.unset",
			Pipeline: project,
			App:      service,
			Resource: "secret",
			Message:  fmt.Sprintf("unset key=%q env=%q", key, env),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (h *SecretsHandler) fail(w http.ResponseWriter, op string, err error) {
	if shadow := secrets.AsShadowed(err); shadow != nil {
		// 409 + structured body so the CLI can render a helpful
		// "this will override project-shared X; pass --force to
		// proceed" message instead of just "conflict".
		writeErrExtra(w, http.StatusConflict, err.Error(), "shadowed", map[string]any{
			"key":   shadow.Key,
			"scope": shadow.Scope,
		})
		return
	}
	switch {
	case errors.Is(err, secrets.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, secrets.ErrNotFound, "secret"))
	case errors.Is(err, projects.ErrNotFound):
		writeErr(w, http.StatusNotFound, notFoundMsg(err, projects.ErrNotFound, "project"))
	case errors.Is(err, secrets.ErrInvalid):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, kube.ErrServiceRenamed):
		writeErr(w, http.StatusConflict, kube.ErrServiceRenamed.Error())
	case errors.Is(err, kube.ErrEnvInBin):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, projects.ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, kube.ErrProjectDeleting):
		writeErr(w, http.StatusConflict, kube.ErrProjectDeleting.Error())
	default:
		h.Logger.Error("secrets handler", "op", op, "err", err)
		if writeTimedOut(w, err) {
			return
		}
		writeErr(w, http.StatusInternalServerError, "internal")
	}
}
