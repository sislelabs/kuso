package kusoApi

import "github.com/go-resty/resty/v2"

// ServiceChangesPreview is POST .../changes?dryRun=true: what the changes
// would do. Values are never echoed.
type ServiceChangesPreview struct {
	DryRun bool `json:"dryRun"`
	Env    []struct {
		Name   string `json:"name"`
		Action string `json:"action"` // add | change | remove | absent
	} `json:"env"`
	Patch *struct {
		Before map[string]any `json:"before"`
		After  map[string]any `json:"after"`
	} `json:"patch"`
	RollsOut bool `json:"rollsOut"`
}

// AddonUpdatePreview is PATCH .../addons/{a}?dryRun=true.
type AddonUpdatePreview struct {
	DryRun  bool `json:"dryRun"`
	Changes []struct {
		Field string `json:"field"`
		From  any    `json:"from"`
		To    any    `json:"to"`
	} `json:"changes"`
	Restarts bool `json:"restarts"`
}

// PreviewServiceChanges validates req like ApplyServiceChanges and says what
// it would change, writing nothing.
func (k *KusoClient) PreviewServiceChanges(project, service string, req ServiceChangesRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/projects/" + esc(project) + "/services/" + esc(service) + "/changes?dryRun=true")
}

// PreviewAddonUpdate is UpdateAddon as a dry run.
func (k *KusoClient) PreviewAddonUpdate(project, addon string, req UpdateAddonRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Patch("/api/projects/" + esc(project) + "/addons/" + esc(addon) + "?dryRun=true")
}
