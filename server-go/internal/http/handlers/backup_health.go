package handlers

import (
	"context"
	"maps"
	"net/http"
	"time"

	"kuso/server/internal/backuphealth"
	"kuso/server/internal/registrybackup"
	"kuso/server/internal/snapshot"
)

// BackupHealth implements GET /api/admin/backup-health — surfaces
// whether the control-plane DB is actually being backed up off-cluster
// (the kuso-postgres-backup CronJob is opt-in and self-suspends
// silently). The settings UI renders the verdict as a banner. The
// computation + watcher live in the backuphealth package so the
// background Watcher and this endpoint share one implementation.
func (h *BackupHandler) BackupHealth(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "backup health unavailable: no kube client")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	get := h.health().Get
	if r.URL.Query().Get("refresh") == "true" {
		get = h.health().Refresh
	}
	body, at, err := get(ctx, h.computeBackupHealth)
	if err != nil {
		w.Header().Set("Retry-After", "10")
		writeErr(w, http.StatusServiceUnavailable, "backup health is still being collected, retry shortly")
		return
	}
	out := maps.Clone(body)
	out["checkedAt"] = at.UTC().Format(time.RFC3339)
	writeJSON(w, http.StatusOK, out)
}

// backupHealthFresh is well under the 60s poll; backupHealthMax covers an
// admin who comes back to the tab; backupHealthBudget bounds one collection.
const (
	backupHealthFresh  = 30 * time.Second
	backupHealthMax    = 10 * time.Minute
	backupHealthBudget = 2 * time.Minute
)

func (h *BackupHandler) health() *snapshot.Cache[map[string]any] {
	h.healthOnce.Do(func() {
		h.healthSnap = &snapshot.Cache[map[string]any]{Fresh: backupHealthFresh, Max: backupHealthMax, Timeout: backupHealthBudget}
	})
	return h.healthSnap
}

// addonBackupRow is an addon's backup health with its last restore test.
type addonBackupRow struct {
	backuphealth.AddonBackupStatus
	RestoreTest *RestoreTestStatus `json:"restoreTest,omitempty"`
}

func (h *BackupHandler) computeBackupHealth(ctx context.Context) (map[string]any, error) {
	addons, addonsComplete := backuphealth.ComputeAddons(ctx, h.Kube, h.Namespace)
	if !backuphealth.ApplyPITR(ctx, h.Kube, h.Namespace, addons) {
		addonsComplete = false
	}
	tests, err := restoreTests(ctx, h.DB)
	if err != nil {
		h.Logger.Warn("backup health: read restore tests", "err", err)
	}
	rows := make([]addonBackupRow, len(addons))
	for i, a := range addons {
		rows[i] = addonBackupRow{AddonBackupStatus: a}
		if t, ok := tests[a.Project+"/"+a.Addon]; ok {
			rows[i].RestoreTest = &t
		}
	}
	volumes, volumesComplete := backuphealth.ComputeServiceVolumes(ctx, h.Kube, h.Namespace)
	cp := backuphealth.Compute(ctx, h.Kube, h.Namespace)
	keys := backuphealth.ComputeBackupKeys(ctx, h.Kube, time.Now(), cp.Configured)
	// null when its state can't be read.
	var images *registrybackup.Health
	if h.DB != nil {
		if s, err := registrybackup.ReadState(ctx, h.DB); err != nil {
			h.Logger.Warn("backup health: registry backup state", "err", err)
		} else {
			j := s.Judge(time.Now())
			images = &j
		}
	}
	// null when it can't be read.
	var testsOn *bool
	if h.DB != nil {
		if on, err := h.DB.RestoreTestsOn(ctx); err != nil {
			h.Logger.Warn("backup health: restore test setting", "err", err)
		} else {
			testsOn = &on
		}
	}
	return map[string]any{
		"restoreTestsEnabled": testsOn,
		"backup":              cp,
		"registryGC":          backuphealth.RegistryGC(ctx, h.Kube, h.Namespace),
		"registryBackup":      images,
		// Per-addon backup CronJob health. Previously invisible: an
		// addon with spec.backup whose runs all failed on a missing
		// kuso-backup-s3 Secret reported nothing on any kuso surface.
		// addonBackupsComplete=false → a list/GET failed mid-sweep and
		// rows may be missing; don't treat the set as authoritative.
		"addonBackups":         rows,
		"addonBackupsHealthy":  backuphealth.AddonsHealthy(addons),
		"addonBackupsComplete": addonsComplete,
		// Per-service volume backups. A volume without a working backup is
		// healthy=false here; the watcher only alerts on scheduled ones.
		// serviceVolumesComplete=false → a list failed mid-sweep.
		"serviceVolumes":         volumes,
		"serviceVolumesHealthy":  backuphealth.ServiceVolumesHealthy(volumes),
		"serviceVolumesComplete": volumesComplete,
		// Bucket protection (versioning / object lock), plain-http
		// endpoint, and which projects use their own key. Null when
		// backup storage is not configured.
		"bucket": computeBackupBucketSafety(ctx, h.Kube, h.Namespace),
		// Backup encryption keys never exported (kuso backup keys export):
		// a lost cluster takes every dump they sealed with it. backupKeys
		// carries the verdict: a key unexported past the grace period is
		// unhealthy, and the watcher alerts on it. The two flat fields are
		// kept for older CLIs.
		"backupKeys":           keys,
		"backupKeysUnexported": keys.Unexported,
		"backupKeysComplete":   keys.Complete,
	}, ctx.Err()
}
