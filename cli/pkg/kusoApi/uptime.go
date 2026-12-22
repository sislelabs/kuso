package kusoApi

import "github.com/go-resty/resty/v2"

// PatchProjectUptimeBody is a PATCH /api/projects/{project} body that
// touches only spec.uptime.
type PatchProjectUptimeBody struct {
	Uptime UptimePatch `json:"uptime"`
}

type UptimeServiceStatus struct {
	Service       string `json:"service"`
	Env           string `json:"env"`
	State         string `json:"state"`
	Reason        string `json:"reason,omitempty"`
	Since         string `json:"since,omitempty"`
	LastCheckedAt string `json:"lastCheckedAt,omitempty"`
	LatencyMs     int64  `json:"latencyMs,omitempty"`
	StatusCode    int    `json:"statusCode,omitempty"`
	Error         string `json:"error,omitempty"`
	URL           string `json:"url"`
}

// UptimeStatus is the GET /api/projects/{project}/uptime response.
// Enabled=false means the instance-wide kill switch is set.
type UptimeStatus struct {
	Enabled  bool                  `json:"enabled"`
	Services []UptimeServiceStatus `json:"services"`
}

func (k *KusoClient) GetProjectUptime(project string) (*resty.Response, error) {
	return k.client.Get("/api/projects/" + esc(project) + "/uptime")
}

// FleetUptime is the GET /api/uptime response: every project the caller
// can see.
type FleetUptime struct {
	Enabled  bool                             `json:"enabled"`
	Projects map[string][]UptimeServiceStatus `json:"projects"`
}

func (k *KusoClient) GetFleetUptime() (*resty.Response, error) {
	return k.client.Get("/api/uptime")
}

func (k *KusoClient) PatchProjectUptime(project string, patch UptimePatch) (*resty.Response, error) {
	k.client.SetBody(PatchProjectUptimeBody{Uptime: patch})
	return k.client.Patch("/api/projects/" + esc(project))
}
