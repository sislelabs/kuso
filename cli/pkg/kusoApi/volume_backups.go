package kusoApi

import (
	"net/url"

	"github.com/go-resty/resty/v2"
)

// VolumeBackupSettings mirrors the server's projects.VolumeBackupPatch.
type VolumeBackupSettings struct {
	Enabled       bool   `json:"enabled"`
	Schedule      string `json:"schedule,omitempty"`
	RetentionDays *int   `json:"retentionDays,omitempty"`
	StopDuring    bool   `json:"stopDuring,omitempty"`
}

// RunVolumeBackupRequest starts a backup now. Stop nil = the volume's setting.
type RunVolumeBackupRequest struct {
	Env  string `json:"env,omitempty"`
	Stop *bool  `json:"stop,omitempty"`
}

// RestoreVolumeRequest restores a stored backup, into a new volume (Into) or
// in place (Confirm = the volume's name).
type RestoreVolumeRequest struct {
	Env          string `json:"env,omitempty"`
	Key          string `json:"key"`
	Into         string `json:"into,omitempty"`
	Confirm      string `json:"confirm,omitempty"`
	SkipSnapshot bool   `json:"skipSnapshot,omitempty"`
	SizeGi       int    `json:"sizeGi,omitempty"`
}

func volumesPath(project, service string) string {
	return "/api/projects/" + esc(project) + "/services/" + esc(service) + "/volumes"
}

// VolumeBackupStatus reports what each volume of the env has.
func (k *KusoClient) VolumeBackupStatus(project, service, env string) (*resty.Response, error) {
	return k.client.Get(volumesPath(project, service) + "/backups" + envQuery(env))
}

// ListVolumeBackups lists a volume's stored backups, newest first.
func (k *KusoClient) ListVolumeBackups(project, service, volume, env string) (*resty.Response, error) {
	return k.client.Get(volumesPath(project, service) + "/" + esc(volume) + "/backups" + envQuery(env))
}

// RunVolumeBackup starts a backup now. 202 {"job", "stops"}.
func (k *KusoClient) RunVolumeBackup(project, service, volume string, req RunVolumeBackupRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(volumesPath(project, service) + "/" + esc(volume) + "/backups/run")
}

// RestoreVolumeBackup starts a restore. 201 {"job", "into", "stops"}.
func (k *KusoClient) RestoreVolumeBackup(project, service, volume string, req RestoreVolumeRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post(volumesPath(project, service) + "/" + esc(volume) + "/backups/restore")
}

// VolumeBackupJob reads the state of a backup or restore Job.
func (k *KusoClient) VolumeBackupJob(project, service, volume, job, env string) (*resty.Response, error) {
	return k.client.Get(volumesPath(project, service) + "/" + esc(volume) + "/backups/jobs/" + esc(job) + envQuery(env))
}

// DownloadVolumeBackup streams a stored backup, decrypted (.tar.gz). Admin.
func (k *KusoClient) DownloadVolumeBackup(project, service, volume, key, env string) (*resty.Response, error) {
	q := url.Values{"key": {key}}
	if env != "" {
		q.Set("env", env)
	}
	return k.Download(volumesPath(project, service) + "/" + esc(volume) + "/backups/object?" + q.Encode())
}
