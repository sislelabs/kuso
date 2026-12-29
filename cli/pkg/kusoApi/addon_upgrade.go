package kusoApi

import "github.com/go-resty/resty/v2"

// AddonUpgradeRequest starts a copy of a Postgres addon into a new one. Nil
// fields keep the source's value.
type AddonUpgradeRequest struct {
	To          string  `json:"to,omitempty"`
	Into        string  `json:"into"`
	Variant     *string `json:"variant,omitempty"`
	Size        *string `json:"size,omitempty"`
	StorageSize *string `json:"storageSize,omitempty"`
	HA          bool    `json:"ha,omitempty"`
	AddonReplace
}

// AddonReplace allows a copy into an addon that holds data of its own.
type AddonReplace struct {
	ConfirmReplace string `json:"confirmReplace,omitempty"`
	SkipSnapshot   bool   `json:"skipSnapshot,omitempty"`
}

func upgradePath(project, addon string) string {
	return "/api/projects/" + esc(project) + "/addons/" + esc(addon) + "/upgrade"
}

// GetAddonUpgrade reports the upgrade an addon takes part in.
func (k *KusoClient) GetAddonUpgrade(project, addon string) (*resty.Response, error) {
	return k.client.Get(upgradePath(project, addon))
}

// StartAddonUpgrade creates the new addon and copies into it.
func (k *KusoClient) StartAddonUpgrade(project, addon string, req AddonUpgradeRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(upgradePath(project, addon))
}

// SwitchAddonUpgrade moves every service to the new addon.
func (k *KusoClient) SwitchAddonUpgrade(project, addon string, replace AddonReplace) (*resty.Response, error) {
	k.client.SetBody(struct {
		Confirm string `json:"confirm"`
		AddonReplace
	}{addon, replace})
	return k.client.Post(upgradePath(project, addon) + "/switch")
}

// RollbackAddonUpgrade moves every service back to the old addon.
func (k *KusoClient) RollbackAddonUpgrade(project, addon string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"confirm": addon})
	return k.client.Post(upgradePath(project, addon) + "/rollback")
}
