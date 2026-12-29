package kusoApi

import "github.com/go-resty/resty/v2"

// RegistryBackupSettings is PUT /api/admin/registry-backup. nil = unchanged.
type RegistryBackupSettings struct {
	Enabled       *bool   `json:"enabled,omitempty"`
	Schedule      *string `json:"schedule,omitempty"`
	RetentionDays *int    `json:"retentionDays,omitempty"`
}

// RestoreRegistryRequest restores a snapshot ("" = the newest), of one
// project when Project is set.
type RestoreRegistryRequest struct {
	Snapshot string `json:"snapshot,omitempty"`
	Project  string `json:"project,omitempty"`
	DryRun   bool   `json:"dryRun,omitempty"`
}

func (k *KusoClient) RegistryBackup() (*resty.Response, error) {
	return k.client.Get("/api/admin/registry-backup")
}

func (k *KusoClient) SetRegistryBackup(s RegistryBackupSettings) (*resty.Response, error) {
	k.client.SetBody(s)
	return k.client.Put("/api/admin/registry-backup")
}

func (k *KusoClient) RunRegistryBackup() (*resty.Response, error) {
	return k.client.Post("/api/admin/registry-backup/run")
}

func (k *KusoClient) ListRegistryBackups() (*resty.Response, error) {
	return k.client.Get("/api/admin/registry-backup/snapshots")
}

func (k *KusoClient) RestoreRegistryBackup(req RestoreRegistryRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/admin/registry-backup/restore")
}

// SetRestoreTests turns the nightly restore tests on or off.
func (k *KusoClient) SetRestoreTests(on bool) (*resty.Response, error) {
	k.client.SetBody(map[string]bool{"enabled": on})
	return k.client.Put("/api/admin/settings/restore-tests")
}
