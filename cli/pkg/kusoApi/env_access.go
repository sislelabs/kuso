package kusoApi

import "github.com/go-resty/resty/v2"

// EnvAccess is GET .../envs/{env}/access.
type EnvAccess struct {
	Password struct {
		Enabled  bool   `json:"enabled"`
		Username string `json:"username,omitempty"`
		// Source: "environment", or "project" for a preview.
		Source string `json:"source,omitempty"`
	} `json:"password"`
	Maintenance EnvMaintenance `json:"maintenance"`
}

// EnvMaintenance is the body and response of PUT .../envs/{env}/maintenance.
type EnvMaintenance struct {
	Enabled           bool   `json:"enabled"`
	Message           string `json:"message,omitempty"`
	RetryAfterSeconds int    `json:"retryAfterSeconds,omitempty"`
}

// EnvPasswordRequest: an empty Password asks the server to generate one.
type EnvPasswordRequest struct {
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
}

// EnvPasswordResult carries Password only when the server generated it.
type EnvPasswordResult struct {
	Username  string `json:"username"`
	Password  string `json:"password,omitempty"`
	Generated bool   `json:"generated"`
}

func envAccessPath(project, service, env, leaf string) string {
	return "/api/projects/" + esc(project) + "/services/" + esc(service) + "/envs/" + esc(env) + "/" + leaf
}

func (k *KusoClient) GetEnvAccess(project, service, env string) (*resty.Response, error) {
	return k.client.Get(envAccessPath(project, service, env, "access"))
}

func (k *KusoClient) SetEnvPassword(project, service, env string, req EnvPasswordRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put(envAccessPath(project, service, env, "password"))
}

func (k *KusoClient) ClearEnvPassword(project, service, env string) (*resty.Response, error) {
	return k.client.Delete(envAccessPath(project, service, env, "password"))
}

func (k *KusoClient) SetEnvMaintenance(project, service, env string, req EnvMaintenance) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put(envAccessPath(project, service, env, "maintenance"))
}
