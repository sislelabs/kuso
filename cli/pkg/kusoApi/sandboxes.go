// Sandbox API client. Mirrors server-go/internal/runs/sandbox.go and
// server-go/internal/http/handlers/sandboxes.go.

package kusoApi

import (
	"net/url"
	"strconv"
	"time"

	"github.com/go-resty/resty/v2"
)

// CreateSandboxRequest is the body of POST /api/projects/{p}/sandboxes.
type CreateSandboxRequest struct {
	Service             string              `json:"service,omitempty"`
	Env                 string              `json:"env,omitempty"`
	Image               string              `json:"image,omitempty"`
	TTL                 string              `json:"ttl,omitempty"`
	Size                string              `json:"size,omitempty"`
	Storage             string              `json:"storage,omitempty"`
	Repo                *SandboxRepoRequest `json:"repo,omitempty"`
	Vars                []RunEnvVar         `json:"vars,omitempty"`
	AllowProductionData bool                `json:"allowProductionData,omitempty"`
}

type SandboxRepoRequest struct {
	Ref string `json:"ref,omitempty"`
}

// Sandbox is the server's runs.Sandbox.
type Sandbox struct {
	Name      string    `json:"name"`
	Project   string    `json:"project"`
	Service   string    `json:"service,omitempty"`
	Env       string    `json:"env"`
	Image     string    `json:"image"`
	Phase     string    `json:"phase"`
	Message   string    `json:"message,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	CreatedBy string    `json:"createdBy,omitempty"`
	Size      string    `json:"size,omitempty"`
	Storage   string    `json:"storage,omitempty"`
	Repo      *struct {
		URL string `json:"url"`
		Ref string `json:"ref"`
	} `json:"repo,omitempty"`
	ProductionData bool     `json:"productionData,omitempty"`
	Withheld       []string `json:"withheld,omitempty"`
	Secrets        []string `json:"secrets,omitempty"`
}

// SandboxExecRequest is the body of POST .../sandboxes/{s}/exec.
type SandboxExecRequest struct {
	Command        []string `json:"command"`
	Stdin          string   `json:"stdin,omitempty"`
	Base64         bool     `json:"base64,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
}

// SandboxExecResult is the server's answer to an exec.
type SandboxExecResult struct {
	ExitCode  *int   `json:"exitCode,omitempty"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	Base64    bool   `json:"base64,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

func sandboxesPath(project string) string { return "/api/projects/" + esc(project) + "/sandboxes" }

func sandboxPath(project, name string) string { return sandboxesPath(project) + "/" + esc(name) }

// ListSandboxes lists a project's sandboxes; env "" is every environment's.
func (k *KusoClient) ListSandboxes(project, env string) (*resty.Response, error) {
	p := sandboxesPath(project)
	if env != "" {
		p += "?env=" + url.QueryEscape(env)
	}
	return k.client.Get(p)
}

func (k *KusoClient) CreateSandbox(project string, req CreateSandboxRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(sandboxesPath(project))
}

func (k *KusoClient) GetSandbox(project, name string) (*resty.Response, error) {
	return k.client.Get(sandboxPath(project, name))
}

func (k *KusoClient) ExtendSandbox(project, name, ttl string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"ttl": ttl})
	return k.client.Post(sandboxPath(project, name) + "/extend")
}

func (k *KusoClient) DeleteSandbox(project, name string) (*resty.Response, error) {
	return k.client.Delete(sandboxPath(project, name))
}

func (k *KusoClient) SandboxLogs(project, name, container string, tail int) (*resty.Response, error) {
	p := sandboxPath(project, name) + "/logs?container=" + url.QueryEscape(container)
	if tail > 0 {
		p += "&tail=" + strconv.Itoa(tail)
	}
	return k.client.Get(p)
}

// ExecSandbox runs a command in a sandbox. It is sent without the
// per-request timeout: the server bounds it by req.TimeoutSeconds.
func (k *KusoClient) ExecSandbox(project, name string, req SandboxExecRequest) (*resty.Response, error) {
	if err := k.ensureReady(); err != nil {
		return nil, err
	}
	r := k.client.dl.R().
		SetAuthScheme("Bearer").
		SetAuthToken(k.client.token).
		SetHeader("Host", k.client.host).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("User-Agent", k.client.ua).
		SetBody(req)
	return r.Post(sandboxPath(project, name) + "/exec")
}
