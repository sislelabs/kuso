package handlers

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// GET /api/projects/{project}/services/{service}/shared-env-keys
// Returns the available keys (grouped by source secret) plus the
// service's current subscription list. ?reveal=true adds the subscribed
// keys' values for callers with secrets:read.
func (h *ProjectsHandler) GetSharedEnvKeys(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	out, err := h.Svc.ListSubscribableSharedKeys(ctx, project, chi.URLParam(r, "service"))
	if err != nil {
		h.fail(w, "list subscribable shared keys", err)
		return
	}
	if r.URL.Query().Get("reveal") == "true" && callerCanReadSecrets(ctx, h.DB, project) {
		if out.Values, err = h.Svc.SharedEnvValues(ctx, project, out.Subscribed); err != nil {
			h.fail(w, "reveal shared keys", err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

type setSharedEnvKeysRequest struct {
	Keys     []string `json:"keys"`
	Expected []string `json:"expected"`
}

// PUT /api/projects/{project}/services/{service}/shared-env-keys
// Body: { "keys": ["DATABASE_URL", "JWT_SECRET", ...] }
// Replaces the subscription list outright. Pass [] (non-nil empty)
// to subscribe to nothing; the dashboard's "Add all" / "Clear all"
// buttons fan out to this same endpoint. Optional "expected" is the
// list the client read; a mismatch with the live list is a 409.
func (h *ProjectsHandler) SetSharedEnvKeys(w http.ResponseWriter, r *http.Request) {
	var body setSharedEnvKeysRequest
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	// json.Decode leaves Keys == nil when the field is missing, which
	// the service layer rejects (nil means "stay in legacy mode" and
	// has to be requested explicitly via a separate verb). Coerce nil
	// to [] so a caller-side typo doesn't accidentally revert the
	// subscription.
	if body.Keys == nil {
		body.Keys = []string{}
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	updated, err := h.Svc.SetSharedEnvKeys(ctx, project, chi.URLParam(r, "service"), body.Keys, body.Expected)
	if err != nil {
		h.fail(w, "set sharedEnvKeys", err)
		return
	}
	// SECURITY: the echoed KusoService carries spec.envVars with
	// PLAINTEXT values and a repo URL that may embed a clone token.
	// This route is gated at EDITOR, but reading env VALUES requires
	// secrets:read (admin) — so without these two calls an editor
	// learned every secret on the service simply by toggling a shared
	// key, bypassing the mask every sibling read path applies. Both
	// helpers no-op for callers who legitimately may read.
	maskServiceEnvIfNeeded(ctx, h.DB, project, updated)
	redactServiceRepoIfNeeded(ctx, h.DB, project, updated)
	writeJSON(w, http.StatusOK, updated)
}

// refuseSharedShadow refuses a new service value for a name the service
// takes from a shared secret (env share): the service value wins in the
// pod, so the shared one would silently stop reaching it. force goes
// ahead, as secret set's does. Editing a value the service already has is
// not a new shadow.
func (h *ProjectsHandler) refuseSharedShadow(ctx context.Context, w http.ResponseWriter, project, service string, sets []projects.EnvVar, force bool) bool {
	if force || len(sets) == 0 {
		return false
	}
	svc, err := h.Svc.GetService(ctx, project, service)
	if err != nil {
		return false // the write itself reports the missing service
	}
	h.Svc.EnrichServiceWithManagedSecretKeys(ctx, project, service, svc)
	for _, set := range sets {
		name := set.Name
		if !slices.Contains(svc.Spec.SharedEnvKeys, name) || slices.ContainsFunc(svc.Spec.EnvVars, func(e kube.KusoEnvVar) bool { return e.Name == name }) {
			continue
		}
		writeErrExtra(w, http.StatusConflict, fmt.Sprintf(
			"%s/%s takes %s from a shared secret (env share); a service value of the same name would replace it in the pods. Run 'kuso env unshare %s %s %s' first, or pass --force (API: \"force\": true) to override it",
			project, service, name, project, service, name), "shadowed", map[string]any{"key": name, "scope": "shared"})
		return true
	}
	// r9:SL-10: the same for a key an addon the service uses provides
	// (DATABASE_URL from db): a typo'd value would win over the addon's. A
	// reference to that very key (${{ db.DATABASE_URL }}) changes nothing.
	own := map[string]bool{}
	for _, e := range svc.Spec.EnvVars {
		own[e.Name] = true
	}
	h.Svc.EnrichServiceWithAddonSecretKeys(ctx, project, service, svc)
	for _, set := range sets {
		name := set.Name
		i := slices.IndexFunc(svc.Spec.EnvVars, func(e kube.KusoEnvVar) bool { return e.Name == name && projects.IsAddonMount(e) })
		if own[name] || i < 0 {
			continue
		}
		addon := svc.Spec.EnvVars[i].Addon
		if ref, ok, _ := projects.ParseVarRef(set.Value); ok && ref.Key == name && (ref.Name == addon || ref.Name == project+"-"+addon) {
			continue
		}
		writeErrExtra(w, http.StatusConflict, fmt.Sprintf(
			"%s/%s takes %s from addon %s; a service value of the same name would replace it in the pods. Pass --force (API: \"force\": true) if you mean to override it",
			project, service, name, addon), "shadowed", map[string]any{"key": name, "scope": "addon", "addon": addon})
		return true
	}
	return false
}
