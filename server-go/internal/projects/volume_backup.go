package projects

import (
	"fmt"
	"strings"

	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
)

// DefaultVolumeBackupSchedule is used when backups are turned on without a
// schedule. Off the hour, so it doesn't start with every addon's nightly
// dump.
const DefaultVolumeBackupSchedule = "30 2 * * *"

// VolumeBackupPatch is the wire shape of a volume's backup settings.
type VolumeBackupPatch struct {
	Enabled       bool   `json:"enabled"`
	Schedule      string `json:"schedule,omitempty"`
	RetentionDays *int   `json:"retentionDays,omitempty"`
	StopDuring    bool   `json:"stopDuring,omitempty"`
}

// VolumeBackupPatchFrom is the patch that keeps b as it is.
func VolumeBackupPatchFrom(b *kube.KusoVolumeBackup) *VolumeBackupPatch {
	if b == nil {
		return nil
	}
	return &VolumeBackupPatch{Enabled: b.Enabled, Schedule: b.Schedule, RetentionDays: b.RetentionDays, StopDuring: b.StopDuring}
}

// Normalized is the stored form: the schedule as Kubernetes takes it, the
// default one filled in. nil for a nil patch.
func (p *VolumeBackupPatch) Normalized() *kube.KusoVolumeBackup {
	if p == nil {
		return nil
	}
	out := &kube.KusoVolumeBackup{Enabled: p.Enabled, Schedule: strings.Join(strings.Fields(p.Schedule), " "), RetentionDays: p.RetentionDays, StopDuring: p.StopDuring}
	if norm, err := cronsched.Normalize(out.Schedule); err == nil {
		out.Schedule = norm
	}
	if out.Enabled && out.Schedule == "" {
		out.Schedule = DefaultVolumeBackupSchedule
	}
	return out
}

func validateVolumeBackup(v VolumePatch) error {
	if v.Backup == nil {
		return nil
	}
	if s := strings.Join(strings.Fields(v.Backup.Schedule), " "); s != "" {
		if _, err := cronsched.Normalize(s); err != nil {
			return fmt.Errorf("%w: volume %q: backup schedule: %v", ErrInvalid, v.Name, err)
		}
	}
	if d := v.Backup.RetentionDays; d != nil && (*d < 0 || *d > 36500) {
		return fmt.Errorf("%w: volume %q: backup retentionDays must be between 0 (keep forever) and 36500", ErrInvalid, v.Name)
	}
	return nil
}

// checkVolumeBackupAllowed refuses backup settings that would never run.
func checkVolumeBackupAllowed(svc *kube.KusoService, v VolumePatch, bk *kube.KusoVolumeBackup) error {
	if bk == nil || !bk.Enabled {
		return nil
	}
	if g := svc.Labels[labelEnv]; g != "" && g != "production" {
		return fmt.Errorf("%w: volume %q: scheduled backups run for production only, and this service belongs to environment %s; take one with \"kuso service volume backup run\" instead", ErrInvalid, v.Name, g)
	}
	if mode, _ := normalizeAccessMode(v.AccessMode); mode == "ReadWriteOncePod" && !bk.StopDuring {
		return fmt.Errorf("%w: volume %q is ReadWriteOncePod, so nothing else can read it while the service runs; set stopDuring to back it up", ErrInvalid, v.Name)
	}
	return nil
}
