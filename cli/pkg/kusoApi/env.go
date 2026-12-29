// Env vars + secrets API client.
//
// Env vars live on KusoService.spec.envVars (plain or secretKeyRef-shaped).
// Secrets live in a real Kubernetes Secret named <project>-<service>-secrets,
// auto-mounted via the env's envFromSecrets list. Secret VALUES are never
// returned over the wire — only keys.

package kusoApi

import "github.com/go-resty/resty/v2"

// SetEnvRequest stays a CLI-local type with a loose
// []map[string]any envVars slice — that's the shape the existing
// CLI callers build. apiv1's typed EnvVar uses the same JSON tags
// so the wire round-trip matches; we just don't force every
// caller through the typed constructor.
type SetEnvRequest struct {
	EnvVars []map[string]any `json:"envVars"`
}

type SetSecretRequest struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Optional: scope this secret to one environment. Empty means
	// "shared" — applies to every env of the service.
	Env string `json:"env,omitempty"`
	// Force=true bypasses the server-side shadow check that warns when
	// this service-scoped value would override a project-shared value
	// of the same key. CLI maps this to --force.
	Force bool `json:"force,omitempty"`
}

func (k *KusoClient) GetEnv(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env")
}

// GetEnvRevealed is GetEnv with ?reveal=true — the server resolves EVERY
// value to plaintext (managed secrets + addon/shared secretKeyRefs) when the
// caller holds secrets:read (admin). A non-admin asking to reveal still gets
// masked values back; the server decides. Used by `kuso env list --reveal`.
// GetEnvScoped returns one environment's own overrides — what
// `kuso env set --env <name>` writes — rather than the service-level list.
func (k *KusoClient) GetEnvScoped(project, service, env string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env?env=" + esc(env))
}

func (k *KusoClient) GetEnvRevealed(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env?reveal=true")
}

func (k *KusoClient) SetEnv(project, service string, req SetEnvRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env")
}

// DeleteEnvVar removes a single env var by name via the per-key endpoint.
// The server's UnsetEnvVar removes ANY form — a CR literal, a secretKeyRef,
// or a managed-secret key alike. This is the correct way to unset: the bulk
// SetEnv (POST /env) only rewrites spec.envVars and CANNOT remove a
// managed-secret value (it lives in <service>-secrets, off the CR), so a
// read-modify-write unset silently left managed secrets behind. A 404 means
// the name was already absent.
func (k *KusoClient) DeleteEnvVar(project, service, name string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/env-vars/" + esc(name))
}

// EnvVarRequest is the wire shape for a per-env override write:
// {value} XOR {secretRef:{name,key}}.
type EnvVarRequest struct {
	Value     string           `json:"value,omitempty"`
	SecretRef *EnvVarSecretRef `json:"secretRef,omitempty"`
}

type EnvVarSecretRef struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// SetEnvScopedVar writes a per-env override onto ONE environment's CR. It
// wins over the service-level value for the same key and survives
// service-level propagation (the env CR is the merge leaf).
func (k *KusoClient) SetEnvScopedVar(project, service, env, name string, req EnvVarRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put("/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs/" + esc(env) + "/env-vars/" + esc(name))
}

// UnsetEnvScopedVar removes a per-env override. 404 when absent on that env.
func (k *KusoClient) UnsetEnvScopedVar(project, service, env, name string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs/" + esc(env) + "/env-vars/" + esc(name))
}

// GetSharedEnvKeys returns the available keys (grouped by source
// secret) + the service's current subscription. Body shape:
//
//	{ "subscribed": ["KEY1", ...], "sources":
//	  [ { "secret": "<project>-shared", "keys": [...] }, ... ] }
//
// Post-v0.16.11 every service has an explicit subscription (the
// startup migration seeds existing services from their currently-
// mounted keys), so the subscribed list is always authoritative.
func (k *KusoClient) GetSharedEnvKeys(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/shared-env-keys")
}

// SetSharedEnvKeys replaces the subscription list. Empty (non-nil)
// slice = subscribe to nothing. The server answers 409 when the stored list
// is no longer expected.
func (k *KusoClient) SetSharedEnvKeys(project, service string, keys, expected []string) (*resty.Response, error) {
	k.client.SetBody(map[string]any{"keys": nonNil(keys), "expected": nonNil(expected)})
	return k.client.Put("/api/projects/" + esc(project) + "/services/" + esc(service) + "/shared-env-keys")
}

// GetSubscribedAddons returns { subscribed: [...], available: [...] } — which
// project addons this service mounts vs. which it could.
func (k *KusoClient) GetSubscribedAddons(project, service string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/subscribed-addons")
}

// SetSubscribedAddons replaces the addon subscription list outright. Empty
// (non-nil) slice = subscribe to no addons. The server answers 409 when the
// stored list is no longer expected.
func (k *KusoClient) SetSubscribedAddons(project, service string, addons, expected []string) (*resty.Response, error) {
	k.client.SetBody(map[string]any{"addons": nonNil(addons), "expected": nonNil(expected)})
	return k.client.Put("/api/projects/" + esc(project) + "/services/" + esc(service) + "/subscribed-addons")
}

// envQuery returns "?env=<name>" or "" — kept inline rather than using
// resty's QueryParam to avoid leaking state into later requests on the
// shared client.
func envQuery(env string) string {
	if env == "" {
		return ""
	}
	// urlEscape (not esc/PathEscape) — this is a query-string value, so
	// it must escape `&`/`=`, matching the log-search query path.
	return "?env=" + urlEscape(env)
}

func (k *KusoClient) ListSecrets(project, service, env string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/services/" + esc(service) + "/secrets" + envQuery(env))
}

func (k *KusoClient) SetSecret(project, service string, req SetSecretRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/secrets")
}

func (k *KusoClient) UnsetSecret(project, service, key, env string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/services/" + esc(service) + "/secrets/" + esc(key) + envQuery(env))
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
