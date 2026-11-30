package kusoApi

import (
	"net/url"

	"github.com/go-resty/resty/v2"
)

// PITRRestoreRequest names the time to restore to and the addon to create.
type PITRRestoreRequest struct {
	TargetTime string `json:"targetTime"`
	Into       string `json:"into"`
}

func pitrPath(project, addon string) string {
	return "/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/pitr"
}

// GetAddonPITR reports continuous archiving's state and the restorable
// windows, or how a restored addon's restore is going.
func (k *KusoClient) GetAddonPITR(project, addon string) (*resty.Response, error) {
	return k.client.Get(pitrPath(project, addon))
}

// SetAddonPITR turns continuous archiving on or off.
func (k *KusoClient) SetAddonPITR(project, addon string, enabled bool) (*resty.Response, error) {
	k.client.SetBody(map[string]bool{"enabled": enabled})
	return k.client.Put(pitrPath(project, addon))
}

// RestoreAddonPITR creates a new addon with the source's data as of a time.
// 201 {"addon","targetTime","phase"}.
func (k *KusoClient) RestoreAddonPITR(project, addon string, req PITRRestoreRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(pitrPath(project, addon) + "/restore")
}

// PurgeAddonPITR deletes the archive of an addon whose archiving is off.
func (k *KusoClient) PurgeAddonPITR(project, addon string) (*resty.Response, error) {
	return k.client.Delete(pitrPath(project, addon) + "/archive?confirm=" + url.QueryEscape(addon))
}
