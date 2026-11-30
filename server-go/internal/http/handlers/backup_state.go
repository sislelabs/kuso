package handlers

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/clusterstate"
	"kuso/server/internal/kube"
)

// MaxStateArchiveBytes caps a cluster-state archive upload. The router lifts
// its global body cap to this for /api/admin/restore/state only.
const MaxStateArchiveBytes = 64 << 20

// DownloadState implements GET /api/admin/backup/state: the CRs and Secrets
// of this instance, sealed with the control-plane backup key.
func (h *BackupHandler) DownloadState(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "cluster state unavailable: no kube client")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	key, err := kube.ControlPlaneBackupKey(ctx, h.Kube.Clientset, h.Namespace)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if key == "" {
		writeErr(w, http.StatusConflict, "the "+kube.ControlPlaneBackupKeySecret+" Secret is missing; restart kuso-server to recreate it")
		return
	}
	arch, err := clusterstate.Collect(ctx, h.Kube, h.Namespace)
	if err != nil {
		h.Logger.Error("cluster state: collect", "err", err)
		writeErr(w, http.StatusBadGateway, "collect cluster state: "+err.Error())
		return
	}
	sealed, err := clusterstate.Seal(arch, key)
	if err != nil {
		h.Logger.Error("cluster state: seal", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "critical", Action: "backup.state_download", Resource: "secret",
		Message: fmt.Sprintf("downloaded the cluster state archive (%d secrets, %d objects)", len(arch.Secrets), len(arch.Objects))})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="kuso-state-%s.json.gz.enc"`, time.Now().UTC().Format("20060102T150405Z")))
	_, _ = w.Write(sealed)
}

// RestoreState implements POST /api/admin/restore/state[?dryRun=true]
// [&overwrite=<ns>/<secret>,...]: creates what is missing and reports what
// it left alone.
func (h *BackupHandler) RestoreState(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "restore unavailable: no kube client")
		return
	}
	dryRun := r.URL.Query().Get("dryRun") == "true"
	if !dryRun && !h.takeRestoreToken() {
		writeErr(w, http.StatusTooManyRequests, "restore rate limit exceeded — wait a few minutes between restores")
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(restoreUploadWindow))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(restoreUploadWindow))
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxStateArchiveBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	if len(body) > MaxStateArchiveBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("archive exceeds %d MiB", MaxStateArchiveBytes>>20))
		return
	}
	if !backup.IsEncrypted(body) {
		writeErr(w, http.StatusBadRequest, "not a cluster state archive")
		return
	}
	// Creating thousands of objects must not stop because a client went away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 15*time.Minute)
	defer cancel()
	key := strings.TrimSpace(r.Header.Get("X-Kuso-Backup-Key"))
	if key == "" {
		if key, err = kube.ControlPlaneBackupKey(ctx, h.Kube.Clientset, h.Namespace); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
	}
	arch, err := clusterstate.Open(bufio.NewReader(bytes.NewReader(body)), key)
	if errors.Is(err, clusterstate.ErrWrongKey) {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("the archive does not open with key %s; it was sealed by another cluster: pass that key from the exported bundle (CLI: --key-file)", backup.KeyID(key)))
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	opts := clusterstate.Options{DryRun: dryRun, Overwrite: map[string]bool{}}
	for _, n := range strings.Split(r.URL.Query().Get("overwrite"), ",") {
		if n = strings.TrimSpace(n); n != "" {
			opts.Overwrite[n] = true
		}
	}
	rep, err := clusterstate.Restore(ctx, h.Kube, h.Namespace, arch, opts)
	if err != nil {
		h.Logger.Error("cluster state: restore", "err", err)
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	if !dryRun {
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "critical", Action: "controlplane.restore_state", Resource: "secret",
			Message: fmt.Sprintf("cluster state of %s restored: %d created, %d overwritten, %d kept, %d failed", arch.CreatedAt, len(rep.Created), len(rep.Overwritten), len(rep.Kept), len(rep.Failed))})
	}
	writeJSON(w, http.StatusOK, rep)
}
