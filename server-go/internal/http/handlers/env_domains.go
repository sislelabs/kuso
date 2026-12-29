package handlers

import (
	"context"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

type setEnvDomainsRequest struct {
	Hosts []string `json:"hosts"`
}

type addEnvDomainRequest struct {
	Host string `json:"host"`
	// TLS is what the CLI sends for a service host. Environment hosts always
	// get HTTPS, so false is refused.
	TLS       *bool  `json:"tls"`
	TLSSecret string `json:"tlsSecret"`
	apiv1.DomainRules
	Replace bool `json:"replace"`
}

// PUT /api/projects/{project}/services/{service}/envs/{env}/domains
// Body: { "hosts": ["api-staging.example.com", ...] }
// Replaces the env's AdditionalHosts outright. Use for the dashboard
// Networking section's bulk save; for incremental add/remove the
// CLI uses POST/DELETE variants below.
func (h *ProjectsHandler) SetEnvDomains(w http.ResponseWriter, r *http.Request) {
	var body setEnvDomainsRequest
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if body.Hosts == nil {
		body.Hosts = []string{}
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	updated, err := h.Svc.SetEnvDomains(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"), body.Hosts)
	if err != nil {
		h.fail(w, "set env domains", err)
		return
	}
	maskEnvIfNeeded(ctx, h.DB, project, updated)
	writeJSON(w, http.StatusOK, updated)
}

// POST /api/projects/{project}/services/{service}/envs/{env}/domains
// Body: { "host": "api-staging.example.com" }
// Wildcard hosts need a pre-provisioned cert secret:
// Body: { "host": "*.example.com", "tlsSecret": "wildcard-example-tls" }
// Routing rules of an exact host (path, stripPath, redirectTo, headers)
// are set when any is given; "replace": true also clears them.
func (h *ProjectsHandler) AddEnvDomain(w http.ResponseWriter, r *http.Request) {
	var body addEnvDomainRequest
	if err := decodeStrict(r.Body, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if body.TLS != nil && !*body.TLS {
		writeErr(w, http.StatusBadRequest, "tls: an environment's hosts are always served over HTTPS")
		return
	}
	put := projects.EnvDomain{Host: body.Host, TLSSecret: body.TLSSecret}
	if rules := kube.KusoDomainRules(body.DomainRules); body.Replace || !rules.IsZero() {
		put.Rules = &rules
	}
	updated, err := h.Svc.PutEnvDomain(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"), put)
	if err != nil {
		h.fail(w, "add env domain", err)
		return
	}
	maskEnvIfNeeded(ctx, h.DB, project, updated)
	writeJSON(w, http.StatusCreated, updated)
}

// DELETE /api/projects/{project}/services/{service}/envs/{env}/domains/{host}
func (h *ProjectsHandler) RemoveEnvDomain(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	updated, err := h.Svc.UnbindEnvDomain(ctx, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"), chi.URLParam(r, "host"))
	if err != nil {
		h.fail(w, "remove env domain", err)
		return
	}
	maskEnvIfNeeded(ctx, h.DB, project, updated)
	writeJSON(w, http.StatusOK, updated)
}

// PUT /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}
// Body: {value} XOR {secretRef:{name,key}}. Sets a per-env override that
// wins over the service-level value for the same key (see SetEnvScopedVar).
func (h *ProjectsHandler) SetEnvScopedVar(w http.ResponseWriter, r *http.Request) {
	var wire apiv1.SetEnvVarRequest
	if err := decodeStrict(r.Body, &wire); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service, env := envGroupTarget(ctx, h.Kube, h.Namespace, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"))
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	if refuseConfinedValue(ctx, w, project, wire.Value, wire.SecretRef != nil) {
		return
	}
	// Mask-sentinel guard (defense in depth) — same invariant the bulk
	// SetEnv path enforces. A read-modify-write client that echoed the
	// masked value ("••••••••") back would clobber the real value; refuse
	// the sentinel rather than persist it.
	if wire.Value == envMaskSentinel {
		writeErr(w,

			http.StatusBadRequest, fmt.Sprintf("refusing to write masked sentinel value for %q — env values are admin-only; supply a real value", chi.URLParam(r, "name")))

		return
	}
	// A per-env override replaces what the env runs with, and the caller
	// can't see the stored value, so an execution-bearing name is gated
	// on every write.
	name := chi.URLParam(r, "name")
	fields := projects.ExecEnvNameFields(name)
	var ref map[string]any
	if wire.SecretRef != nil {
		ref = map[string]any{"secretKeyRef": map[string]any{"name": wire.SecretRef.Name, "key": wire.SecretRef.Key}}
	}
	var publicEnv []string
	if svc, err := h.Svc.GetService(ctx, project, service); err == nil {
		publicEnv = svc.Spec.PublicEnv
	}
	if f := projects.ExecEnvValueField(name, wire.Value, ref, publicEnv, h.isService(ctx, project)); f != "" {
		fields = append(fields, f)
	}
	if refuseExecUnlessAdmin(ctx, w, h.DB, project, fields) {
		return
	}
	req := projects.SetEnvVarRequest{Value: wire.Value}
	if wire.SecretRef != nil {
		req.SecretRef = &projects.SetEnvVarSecretRefBody{Name: wire.SecretRef.Name, Key: wire.SecretRef.Key}
	}
	e, err := h.Svc.SetEnvScopedVar(ctx, project, service, env, name, req)
	if err != nil {
		h.fail(w, "set env-scoped var", err)
		return
	}
	h.auditEnvVar(ctx, "service.env.set", project, e, name)
	// Don't echo the full env CR back: it carries every env-var override
	// VALUE in plaintext, and an editor who lacks secrets:read must not
	// see values (the read-secret-values boundary is admin-only). Respond
	// 204 like the bulk SetEnv path — no body, no leaked values.
	w.WriteHeader(http.StatusNoContent)
}

// auditEnvVar records a change of one environment's variable, by name only,
// under the names e is shown as.
func (h *ProjectsHandler) auditEnvVar(ctx context.Context, action, project string, e *kube.KusoEnvironment, name string) {
	if h.Audit == nil {
		return
	}
	service, env := kube.EnvShownAs(project, e)
	verb := map[string]string{"service.env.set": "set", "service.env.unset": "removed"}[action]
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "info",
		Action:   action,
		Pipeline: project,
		App:      service,
		Phase:    env,
		Resource: "kusoenvironment",
		Message:  fmt.Sprintf("%s %s on environment %s", verb, name, env),
	})
}

// DELETE /api/projects/{project}/services/{service}/envs/{env}/env-vars/{name}
func (h *ProjectsHandler) UnsetEnvScopedVar(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := projectCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	service, env := envGroupTarget(ctx, h.Kube, h.Namespace, project, chi.URLParam(r, "service"), chi.URLParam(r, "env"))
	if !requireEnvScope(ctx, w, project, serviceEnvTarget(h.Kube, h.Namespace, project, service, env)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	name := chi.URLParam(r, "name")
	e, err := h.Svc.UnsetEnvScopedVar(ctx, project, service, env, name)
	if err != nil {
		h.fail(w, "unset env-scoped var", err)
		return
	}
	h.auditEnvVar(ctx, "service.env.unset", project, e, name)
	// Don't echo the full env CR back: it carries every env-var override
	// VALUE in plaintext, and an editor who lacks secrets:read must not see
	// values (the read-secret-values boundary is admin-only). Respond 204
	// like the SetEnvScopedVar path — no body, no leaked values.
	w.WriteHeader(http.StatusNoContent)
}
