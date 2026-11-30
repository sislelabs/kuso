// KusoRun API client — one-shot task pods bound to a service's
// most-recent built image. Mirrors server-go/internal/runs/runs.go.

package kusoApi

import "github.com/go-resty/resty/v2"

// CreateRunRequest is the body of POST /api/projects/{p}/services/{s}/runs.
type CreateRunRequest struct {
	Command        []string    `json:"command"`
	Env            []RunEnvVar `json:"env,omitempty"`
	TimeoutSeconds int         `json:"timeoutSeconds,omitempty"`
	// AllowProductionData permits a run in a non-production environment
	// that uses production's database.
	AllowProductionData bool `json:"allowProductionData,omitempty"`
	// Resources overrides the run container's requests/limits (the
	// corev1.ResourceRequirements shape); nil keeps the chart default.
	Resources *RunResources `json:"resources,omitempty"`
}

type RunResources struct {
	Limits   map[string]string `json:"limits,omitempty"`
	Requests map[string]string `json:"requests,omitempty"`
}

// RunEnvVar matches the server's runs.EnvVar.
type RunEnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ListRuns lists a service's runs; env "" is every environment's.
func (k *KusoClient) ListRuns(project, service, env string) (*resty.Response, error) {
	return k.client.Get(runsPath(project, service, env))
}

// CreateRun runs a command in env; "" is production.
func (k *KusoClient) CreateRun(project, service, env string, req CreateRunRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(runsPath(project, service, env))
}

// runsPath is the runs collection of a service, or of one of its
// environments. The environment is in the path because a server from
// before it existed answers 404 there; it would ignore a body field and
// run the command in production.
func runsPath(project, service, env string) string {
	base := "/api/projects/" + esc(project) + "/services/" + esc(service)
	if env == "" {
		return base + "/runs"
	}
	return base + "/envs/" + esc(env) + "/runs"
}

func (k *KusoClient) GetRun(project, run string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/runs/" + esc(run))
}

func (k *KusoClient) CancelRun(project, run string) (*resty.Response, error) {
	return k.client.Post("/api/projects/" + esc(project) + "/runs/" + esc(run) + "/cancel")
}

func (k *KusoClient) DeleteRun(project, run string) (*resty.Response, error) {
	return k.client.Delete("/api/projects/" + esc(project) + "/runs/" + esc(run))
}
