package kusoApi

import (
	"context"
	"net/url"

	"github.com/go-resty/resty/v2"
)

// NeedFix is one way to resolve a "Needs you" item.
type NeedFix struct {
	Label    string         `json:"label"`
	Playbook string         `json:"playbook,omitempty"`
	Target   *FixTargetWire `json:"target,omitempty"`
	Safe     bool           `json:"safe,omitempty"`
	CLI      string         `json:"cli,omitempty"`
	MCP      string         `json:"mcp,omitempty"`
	Link     string         `json:"link,omitempty"`
	Note     string         `json:"note,omitempty"`
}

// FixTargetWire is what a fix acts on, as the server sends it.
type FixTargetWire struct {
	Project string `json:"project"`
	Target  string `json:"target"`
	Env     string `json:"env,omitempty"`
	Host    string `json:"host,omitempty"`
	Key     string `json:"key,omitempty"`
	Size    string `json:"size,omitempty"`
}

// NeedItem is one thing to act on (GET /api/needs).
type NeedItem struct {
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Severity string    `json:"severity"`
	Project  string    `json:"project,omitempty"`
	Service  string    `json:"service,omitempty"`
	Env      string    `json:"env,omitempty"`
	Addon    string    `json:"addon,omitempty"`
	Node     string    `json:"node,omitempty"`
	Title    string    `json:"title"`
	Cause    string    `json:"cause,omitempty"`
	Impact   string    `json:"impact,omitempty"`
	Since    string    `json:"since,omitempty"`
	Fixes    []NeedFix `json:"fixes"`
	Hidden   *struct {
		Until string `json:"until,omitempty"`
	} `json:"hidden,omitempty"`
}

// NeedsView is GET /api/needs.
type NeedsView struct {
	Items   []NeedItem `json:"items"`
	Hidden  int        `json:"hidden"`
	Total   int        `json:"total"`
	Partial []string   `json:"partial,omitempty"`
}

// GetNeeds lists what needs the caller; project "" is every project.
func (k *KusoClient) GetNeeds(project string, all bool) (*resty.Response, error) {
	return k.GetNeedsCtx(context.Background(), project, all)
}

// GetNeedsCtx is GetNeeds bounded by ctx.
func (k *KusoClient) GetNeedsCtx(ctx context.Context, project string, all bool) (*resty.Response, error) {
	q := url.Values{}
	if project != "" {
		q.Set("project", project)
	}
	if all {
		q.Set("all", "true")
	}
	path := "/api/needs"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return k.client.GetCtx(ctx, path)
}

// DismissNeed hides an item until it starts over, or for a while (for:
// "1h", "1d", "7d").
func (k *KusoClient) DismissNeed(id, forDuration string) (*resty.Response, error) {
	body := map[string]string{}
	if forDuration != "" {
		body["for"] = forDuration
	}
	k.client.SetBody(body)
	return k.client.Post("/api/needs/" + esc(id) + "/dismiss")
}

// RestoreNeed shows a dismissed item again.
func (k *KusoClient) RestoreNeed(id string) (*resty.Response, error) {
	return k.client.Delete("/api/needs/" + esc(id) + "/dismiss")
}

// FixRequest is the body of POST /api/projects/{project}/fixes/{playbook}.
type FixRequest struct {
	Target string `json:"target"`
	Env    string `json:"env,omitempty"`
	Host   string `json:"host,omitempty"`
	Key    string `json:"key,omitempty"`
	Value  string `json:"value,omitempty"`
	Size   string `json:"size,omitempty"`
	DryRun bool   `json:"dryRun,omitempty"`
	PlanID string `json:"planId,omitempty"`
}

// FixResult is what a fix or its dry run answers.
type FixResult struct {
	Playbook string `json:"playbook"`
	Title    string `json:"title"`
	What     string `json:"what"`
	Safe     bool   `json:"safe"`
	DryRun   bool   `json:"dryRun"`
	Plan     string `json:"plan"`
	PlanID   string `json:"planId"`
	Call     struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"call"`
	Status int    `json:"status,omitempty"`
	CLI    string `json:"cli"`
	MCP    string `json:"mcp"`
}

// Playbook is one entry of GET /api/fixes.
type Playbook struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	What  string   `json:"what"`
	On    string   `json:"on"`
	Safe  bool     `json:"safe"`
	Needs []string `json:"needs,omitempty"`
}

func (k *KusoClient) ListFixes() (*resty.Response, error) {
	return k.client.Get("/api/fixes")
}

func (k *KusoClient) RunFix(project, playbook string, req FixRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/fixes/" + esc(playbook))
}

// CostEstimate is one priced figure.
type CostEstimate struct {
	CPUMilli  int64    `json:"cpuMilli"`
	MemBytes  int64    `json:"memBytes"`
	DiskBytes int64    `json:"diskBytes"`
	Monthly   *float64 `json:"monthly,omitempty"`
	Currency  string   `json:"currency,omitempty"`
	Text      string   `json:"text"`
}

// CostRates are the instance's prices.
type CostRates struct {
	CPUMonth     float64 `json:"cpuPerMonth"`
	MemGiBMonth  float64 `json:"memGBPerMonth"`
	DiskGiBMonth float64 `json:"diskGBPerMonth"`
	Currency     string  `json:"currency"`
}

// ProjectCost is GET /api/projects/{project}/cost.
type ProjectCost struct {
	Project  string       `json:"project"`
	Rates    CostRates    `json:"rates"`
	Priced   bool         `json:"priced"`
	Total    CostEstimate `json:"total"`
	Services []struct {
		Service string `json:"service"`
		Envs    []struct {
			Env string `json:"env"`
			CostEstimate
		} `json:"envs"`
		CostEstimate
	} `json:"services"`
	Addons []struct {
		Addon string `json:"addon"`
		CostEstimate
	} `json:"addons"`
	Note string `json:"note"`
}

// FleetCost is GET /api/cost.
type FleetCost struct {
	Rates    CostRates `json:"rates"`
	Priced   bool      `json:"priced"`
	Projects []struct {
		Project string `json:"project"`
		CostEstimate
	} `json:"projects"`
	Note string `json:"note"`
}

func (k *KusoClient) GetProjectCost(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/cost")
}

func (k *KusoClient) GetFleetCost() (*resty.Response, error) {
	return k.client.Get("/api/cost")
}

// CapacityResult is one forecast.
type CapacityResult struct {
	Used     float64 `json:"used"`
	Capacity float64 `json:"capacity"`
	PerDay   float64 `json:"perDay"`
	FullAt   string  `json:"fullAt,omitempty"`
	Days     int     `json:"days"`
	Enough   bool    `json:"enough"`
}

// Capacity is GET /api/capacity.
type Capacity struct {
	Volumes []struct {
		Namespace string `json:"namespace"`
		PVC       string `json:"pvc"`
		Project   string `json:"project,omitempty"`
		Addon     string `json:"addon,omitempty"`
		Text      string `json:"text"`
		CapacityResult
	} `json:"volumes"`
	Nodes []struct {
		Node   string         `json:"node"`
		Disk   CapacityResult `json:"disk"`
		Memory CapacityResult `json:"memory"`
	} `json:"nodes"`
	Note string `json:"note"`
}

func (k *KusoClient) GetCapacity(project string) (*resty.Response, error) {
	path := "/api/capacity"
	if project != "" {
		path += "?project=" + url.QueryEscape(project)
	}
	return k.client.Get(path)
}
