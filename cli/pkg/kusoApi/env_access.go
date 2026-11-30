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
	IPAllowList EnvIPAllowList `json:"ipAllowList"`
}

// EnvIPAllowList: Applied is false until the ingress carries the rule. The
// reasons say why a mode can't be turned on (or trusted) on this instance.
type EnvIPAllowList struct {
	Enabled      bool     `json:"enabled"`
	Ranges       []string `json:"ranges,omitempty"`
	BehindProxy  bool     `json:"behindProxy,omitempty"`
	Applied      bool     `json:"applied,omitempty"`
	DirectReason string   `json:"directReason,omitempty"`
	ProxyReason  string   `json:"proxyReason,omitempty"`
}

// EnvIPAllowListRequest is the body of PUT .../envs/{env}/ip-allowlist.
type EnvIPAllowListRequest struct {
	Ranges      []string `json:"ranges"`
	BehindProxy bool     `json:"behindProxy,omitempty"`
}

// PreviewPassword is GET /api/projects/{p}/previews/password.
type PreviewPassword struct {
	Enabled  bool   `json:"enabled"`
	Username string `json:"username,omitempty"`
	// Source: "generated" by kuso, or "secret" made by hand.
	Source   string `json:"source,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Previews int    `json:"previews"`
	Total    int    `json:"total"`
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

func (k *KusoClient) SetEnvIPAllowList(project, service, env string, req EnvIPAllowListRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put(envAccessPath(project, service, env, "ip-allowlist"))
}

func (k *KusoClient) ClearEnvIPAllowList(project, service, env string) (*resty.Response, error) {
	return k.client.Delete(envAccessPath(project, service, env, "ip-allowlist"))
}

func previewPasswordPath(project string) string {
	return "/api/projects/" + esc(project) + "/previews/password"
}

func (k *KusoClient) GetPreviewPassword(project string) (*resty.Response, error) {
	return k.client.Get(previewPasswordPath(project))
}

func (k *KusoClient) SetPreviewPassword(project string, req EnvPasswordRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Put(previewPasswordPath(project))
}

func (k *KusoClient) ClearPreviewPassword(project string) (*resty.Response, error) {
	return k.client.Delete(previewPasswordPath(project))
}
