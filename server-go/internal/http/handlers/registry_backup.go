package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/audit"
	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
	"kuso/server/internal/registrybackup"
)

// registryBackupStatus is GET and PUT /api/admin/registry-backup.
type registryBackupStatus struct {
	registrybackup.State
	NextRun           time.Time             `json:"nextRun,omitzero"`
	StorageConfigured bool                  `json:"storageConfigured"`
	Health            registrybackup.Health `json:"health"`
}

// registryBackupReady gates every route here: admins only, with a cluster
// and a database behind them.
func (h *BackupHandler) registryBackupReady(w http.ResponseWriter, r *http.Request) bool {
	if !requireAdmin(w, r) {
		return false
	}
	if h.DB == nil || h.Kube == nil || h.Kube.Clientset == nil {
		writeErr(w, http.StatusServiceUnavailable, "registry backup unavailable: no database or cluster")
		return false
	}
	return true
}

func (h *BackupHandler) backupStorageConfigured(ctx context.Context) (bool, error) {
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, kube.BackupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil && len(sec.Data["bucket"]) > 0, err
}

func (h *BackupHandler) writeRegistryBackup(ctx context.Context, w http.ResponseWriter, status int, s registrybackup.State) {
	ok, err := h.backupStorageConfigured(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "read backup settings: "+err.Error())
		return
	}
	writeJSON(w, status, registryBackupStatus{State: s, NextRun: s.Due(), StorageConfigured: ok, Health: s.Judge(time.Now())})
}

func (h *BackupHandler) failRegistryBackup(w http.ResponseWriter, what string, err error) {
	switch {
	case errors.Is(err, registrybackup.ErrNoSnapshot):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, registrybackup.ErrNotConfigured), errors.Is(err, registrybackup.ErrNoKey), errors.Is(err, errRegistryBackupBusy):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		h.Logger.Error("registry backup: "+what, "err", err)
		writeErr(w, http.StatusBadGateway, what+": "+err.Error())
	}
}

var errRegistryBackupBusy = errors.New("a registry backup or restore is running or queued; kuso registry backup status shows it")

// RegistryBackup implements GET /api/admin/registry-backup.
func (h *BackupHandler) RegistryBackup(w http.ResponseWriter, r *http.Request) {
	if !h.registryBackupReady(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	s, err := registrybackup.ReadState(ctx, h.DB)
	if err != nil {
		h.failRegistryBackup(w, "read state", err)
		return
	}
	h.writeRegistryBackup(ctx, w, http.StatusOK, s)
}

type putRegistryBackupRequest struct {
	Enabled       *bool   `json:"enabled"`
	Schedule      *string `json:"schedule"`
	RetentionDays *int    `json:"retentionDays"`
}

// PutRegistryBackup implements PUT /api/admin/registry-backup. Fields left
// out keep their value.
func (h *BackupHandler) PutRegistryBackup(w http.ResponseWriter, r *http.Request) {
	if !h.registryBackupReady(w, r) {
		return
	}
	var req putRegistryBackupRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, badBody(err, "enabled, schedule or retentionDays expected"))
		return
	}
	if req.Schedule != nil {
		norm, err := cronsched.Normalize(*req.Schedule)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "schedule: "+err.Error())
			return
		}
		req.Schedule = &norm
	}
	if d := req.RetentionDays; d != nil && (*d < 0 || *d > 3650) {
		writeErr(w, http.StatusBadRequest, "retentionDays must be between 0 (keep everything) and 3650")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	if req.Enabled != nil && *req.Enabled {
		ok, err := h.backupStorageConfigured(ctx)
		if err == nil && !ok {
			err = registrybackup.ErrNotConfigured
		}
		if err == nil {
			_, err = registrybackup.EnsureKey(ctx, h.Kube.Clientset, h.Namespace)
		}
		if err != nil {
			h.failRegistryBackup(w, "enable", err)
			return
		}
	}
	s, err := registrybackup.UpdateState(ctx, h.DB, auditUser(ctx), func(s *registrybackup.State) error {
		if req.Schedule != nil {
			s.Schedule = *req.Schedule
		}
		if req.RetentionDays != nil {
			s.RetentionDays = *req.RetentionDays
		}
		if req.Enabled != nil && *req.Enabled != s.Enabled {
			s.Enabled = *req.Enabled
			if s.Enabled {
				s.EnabledAt, s.FailingSince, s.LastError = time.Now().UTC(), time.Time{}, ""
			}
		}
		return nil
	})
	if err != nil {
		h.failRegistryBackup(w, "save", err)
		return
	}
	h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "info", Action: "backup.registry_settings", Resource: "registry",
		Message: fmt.Sprintf("registry backup enabled=%t schedule=%q retentionDays=%d", s.Enabled, s.Schedule, s.RetentionDays)})
	h.writeRegistryBackup(ctx, w, http.StatusOK, s)
}

// RunRegistryBackup implements POST /api/admin/registry-backup/run. The
// leader takes the request up within seconds.
func (h *BackupHandler) RunRegistryBackup(w http.ResponseWriter, r *http.Request) {
	if !h.registryBackupReady(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	ok, err := h.backupStorageConfigured(ctx)
	if err == nil && !ok {
		err = registrybackup.ErrNotConfigured
	}
	if err == nil {
		_, err = registrybackup.EnsureKey(ctx, h.Kube.Clientset, h.Namespace)
	}
	if err != nil {
		h.failRegistryBackup(w, "start", err)
		return
	}
	h.requestRegistryRun(ctx, w, registrybackup.Request{Kind: registrybackup.KindBackup})
}

func (h *BackupHandler) requestRegistryRun(ctx context.Context, w http.ResponseWriter, req registrybackup.Request) {
	req.By, req.At = auditUser(ctx), time.Now().UTC()
	s, err := registrybackup.UpdateState(ctx, h.DB, req.By, func(s *registrybackup.State) error {
		if s.Request != nil || s.Backup.Active(req.At) || s.Restore.Active(req.At) {
			return errRegistryBackupBusy
		}
		s.Request = &req
		return nil
	})
	if err != nil {
		h.failRegistryBackup(w, "start", err)
		return
	}
	h.Audit.Log(ctx, audit.Entry{User: req.By, Severity: "info", Action: "backup.registry_" + req.Kind, Resource: "registry",
		Message: fmt.Sprintf("registry %s requested (snapshot %q, project %q)", req.Kind, req.Snapshot, req.Project)})
	h.writeRegistryBackup(ctx, w, http.StatusAccepted, s)
}

// registrySnapshot is one row of GET /api/admin/registry-backup/snapshots.
type registrySnapshot struct {
	Name     string   `json:"name"`
	Images   int      `json:"images"`
	Bytes    int64    `json:"bytes"`
	Projects []string `json:"projects,omitempty"`
	Missing  []string `json:"missing,omitempty"`
	// Error: this one can't be read.
	Error string `json:"error,omitempty"`
}

type registrySnapshots struct {
	Snapshots []registrySnapshot `json:"snapshots"`
	// OtherKeys are ids of keys this cluster doesn't have, whose backups
	// are in the bucket too.
	OtherKeys []string `json:"otherKeys"`
}

// maxDescribedSnapshots bounds how many are opened for their contents; older
// ones are listed by name.
const maxDescribedSnapshots = 30

// RegistryBackupSnapshots implements GET /api/admin/registry-backup/snapshots.
func (h *BackupHandler) RegistryBackupSnapshots(w http.ResponseWriter, r *http.Request) {
	if !h.registryBackupReady(w, r) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	v, err := registrybackup.NewWorker(h.DB, h.Kube, h.Namespace, h.Logger).Vault(ctx)
	if err != nil {
		h.failRegistryBackup(w, "open backup storage", err)
		return
	}
	names, err := v.Names(ctx)
	if err != nil {
		h.failRegistryBackup(w, "list", err)
		return
	}
	other, err := v.OtherKeys(ctx)
	if err != nil {
		h.failRegistryBackup(w, "list", err)
		return
	}
	out := registrySnapshots{Snapshots: []registrySnapshot{}, OtherKeys: other}
	for i, n := range names {
		row := registrySnapshot{Name: n}
		if i < maxDescribedSnapshots {
			if s, err := v.Load(ctx, n); err != nil {
				row.Error = err.Error()
			} else {
				row.Images, row.Bytes, row.Projects, row.Missing = len(s.Images), s.Bytes(), s.Projects(), s.Missing
			}
		}
		out.Snapshots = append(out.Snapshots, row)
	}
	writeJSON(w, http.StatusOK, out)
}

type restoreRegistryRequest struct {
	// Snapshot "" is the newest.
	Snapshot string `json:"snapshot"`
	// Project limits it to one project's images.
	Project string `json:"project"`
	DryRun  bool   `json:"dryRun"`
}

// RestoreRegistryBackup implements POST /api/admin/registry-backup/restore.
// It only adds images the registry lacks. dryRun answers with what it would
// push.
func (h *BackupHandler) RestoreRegistryBackup(w http.ResponseWriter, r *http.Request) {
	if !h.registryBackupReady(w, r) {
		return
	}
	var req restoreRegistryRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, badBody(err, "snapshot, project or dryRun expected"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	wk := registrybackup.NewWorker(h.DB, h.Kube, h.Namespace, h.Logger)
	v, err := wk.Vault(ctx)
	if err != nil {
		h.failRegistryBackup(w, "open backup storage", err)
		return
	}
	if req.DryRun {
		plan, _, err := v.Plan(ctx, wk.Registry, req.Snapshot, req.Project)
		if err != nil {
			h.failRegistryBackup(w, "plan", err)
			return
		}
		writeJSON(w, http.StatusOK, plan)
		return
	}
	// Named now, so a backup that finishes meanwhile doesn't change what is
	// restored.
	s, err := v.Load(ctx, req.Snapshot)
	if err != nil {
		h.failRegistryBackup(w, "read snapshot", err)
		return
	}
	h.requestRegistryRun(ctx, w, registrybackup.Request{Kind: registrybackup.KindRestore, Snapshot: s.Name, Project: req.Project})
}
