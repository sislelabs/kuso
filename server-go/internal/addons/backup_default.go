package addons

import (
	"context"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
)

// The nightly window (UTC) default schedules fall in. The addon image update
// window stays clear of it (vulnscan, TestDefaultUpdateWindowAvoidsBackupHour).
const (
	DefaultBackupHour    = 3
	DefaultBackupMinutes = 120
)

// DefaultBackupSchedule is the schedule a new database addon gets when the
// create request doesn't say otherwise: nightly, at a minute that depends on
// its name, so a fleet's dumps don't all start in the same second.
func DefaultBackupSchedule(crName string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(crName))
	m := DefaultBackupHour*60 + int(h.Sum32()%DefaultBackupMinutes)
	return fmt.Sprintf("%d %d * * *", m%60, m/60)
}

// defaultBackupKinds are the datastores whose loss is loss of user data.
// redis/s3 have producers too but are commonly caches or have their own
// replication story, so they stay opt-in.
var defaultBackupKinds = map[string]bool{"postgres": true, "mysql": true, "mongodb": true}

// normalizeBackupSchedule matters more here than for a cron: the CronJob is
// part of the addon's Helm release, so one Kubernetes refuses keeps the whole
// addon from installing.
func normalizeBackupSchedule(s string) (string, error) {
	out, err := cronsched.Normalize(s)
	if err != nil {
		return "", fmt.Errorf("%w: backup schedule: %v", ErrInvalid, err)
	}
	return out, nil
}

// validateCreateBackup checks an explicit create-time schedule. "" is a
// deliberate opt-out and always valid.
func validateCreateBackup(req CreateAddonRequest) error {
	if req.BackupSchedule == nil {
		return nil
	}
	s := strings.TrimSpace(*req.BackupSchedule)
	if s == "" {
		return nil
	}
	if _, err := normalizeBackupSchedule(s); err != nil {
		return err
	}
	if !kube.AddonKindHasBackupProducer(req.Kind) {
		return fmt.Errorf("%w: kuso has no backup producer for kind %s, so a backup schedule would never run; back it up outside kuso", ErrInvalid, req.Kind)
	}
	return nil
}

// createBackup decides spec.backup for a new addon. An explicit schedule
// wins (including "" = no backups). Otherwise a native, non-clone database
// addon is scheduled by default once instance backups are configured;
// without the kuso-backup-s3 Secret every run would no-op.
//
// Clones (preview/env copies, which carry ExtraLabels/ExtraAnnotations) are
// excluded: they hold a copy of production data that the source's own
// backup already covers, and dumping them would multiply that copy in the
// bucket.
func (s *Service) createBackup(ctx context.Context, crName string, req CreateAddonRequest) *kube.KusoBackup {
	if req.BackupSchedule != nil {
		sched := strings.TrimSpace(*req.BackupSchedule)
		if sched == "" {
			return nil
		}
		if norm, err := normalizeBackupSchedule(sched); err == nil {
			sched = norm
		}
		return &kube.KusoBackup{Schedule: sched, RetentionDays: DefaultBackupRetentionDays}
	}
	if !defaultBackupKinds[req.Kind] || req.UseInstanceAddon != "" ||
		len(req.ExtraLabels) > 0 || len(req.ExtraAnnotations) > 0 {
		return nil
	}
	if req.External != nil && (req.External.SecretName != "" || len(req.External.SecretKeys) > 0) {
		return nil
	}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets(s.Namespace).Get(ctx, kube.BackupSecretName, metav1.GetOptions{}); err != nil {
		if !apierrors.IsNotFound(err) {
			slog.Default().Warn("addons: backup settings unreadable; new addon left without a default backup schedule", "kind", req.Kind, "err", err)
		}
		return nil
	}
	return &kube.KusoBackup{Schedule: DefaultBackupSchedule(crName), RetentionDays: DefaultBackupRetentionDays}
}
