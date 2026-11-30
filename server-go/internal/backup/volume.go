package backup

import (
	_ "embed"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// VolumeBackupScript copies a service volume to the bucket.
//
//go:embed scripts/volume-backup.sh
var VolumeBackupScript string

// VolumeRestoreScript puts a volume backup back.
//
//go:embed scripts/volume-restore.sh
var VolumeRestoreScript string

// Object name suffixes of the backup series that share a volume's prefix.
// The scheduled series has none.
const (
	VolumeSuffixManual     = ".manual"
	VolumeSuffixPreRestore = ".pre-restore"
)

// volumeSegment can't be an addon CR's name, so a volume's objects never sit
// under an addon's <project>/<addon>/ prefix.
const volumeSegment = ".volumes"

// VolumeEnvPrefix is the bucket prefix of every volume backup of one env.
// It stays under <project>/, which is all a project-scoped key can reach.
func VolumeEnvPrefix(project, envCR string) string {
	return project + "/" + volumeSegment + "/" + envCR + "/"
}

// VolumePrefix is the bucket prefix of one volume's backups.
func VolumePrefix(project, envCR, volume string) string {
	return VolumeEnvPrefix(project, envCR) + volume + "/"
}

// VolumeSegment is where an addon's name would be in a volume backup's key.
func VolumeSegment() string { return volumeSegment }

const volumeKeySuffix = "-volumes" + keySecretSuffix

// VolumeKeySecretName is the Secret holding the key one env's volume backups
// are encrypted with. kuso-server creates it and nothing deletes it: the
// dumps outlive the env.
func VolumeKeySecretName(envCR string) string { return envCR + volumeKeySuffix }

// EnvForVolumeKeySecret returns the env CR a volume key Secret belongs to.
func EnvForVolumeKeySecret(secret string) (string, bool) {
	env, ok := strings.CutSuffix(secret, volumeKeySuffix)
	return env, ok && env != ""
}

// VolumeBackupCapabilities let the copy read files of any owner. The volume
// is mounted read-only.
var VolumeBackupCapabilities = []corev1.Capability{"DAC_OVERRIDE"}

// VolumeRestoreCapabilities let the restore put back owners, modes
// (including setgid) and file capabilities.
var VolumeRestoreCapabilities = []corev1.Capability{"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "SETFCAP"}
