package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// Point-in-time recovery of single-node postgres addons.
//
//	GET  /api/projects/{p}/addons/{a}/pitr
//	PUT  /api/projects/{p}/addons/{a}/pitr          {enabled}
//	POST /api/projects/{p}/addons/{a}/pitr/restore  {targetTime, into}
//	DELETE /api/projects/{p}/addons/{a}/pitr/archive?confirm={a}

// PITRStatus is what the GET returns.
type PITRStatus struct {
	Enabled   bool `json:"enabled"`
	Supported bool `json:"supported"`
	// Reason says why an unsupported addon is unsupported.
	Reason string `json:"reason,omitempty"`
	// State: off | starting | archiving | behind | failed | gap.
	State  string `json:"state"`
	Detail string `json:"detail,omitempty"`
	// LastArchivedAt: every commit up to here is in the bucket.
	LastArchivedAt string `json:"lastArchivedAt,omitempty"`
	// Window is the newest restorable span; Windows lists them all, oldest
	// first. A gap in archiving separates two windows.
	Window  *pitr.Window  `json:"window,omitempty"`
	Windows []pitr.Window `json:"windows"`
	// LastBaseBackupAt is when the newest usable base backup ended.
	LastBaseBackupAt string `json:"lastBaseBackupAt,omitempty"`
	// Restore is set on an addon created by a point-in-time restore.
	Restore *pitr.RestoreResult `json:"restore,omitempty"`
}

func (h *BackupsHandler) pitrStatus(ctx context.Context, project string, cr *kube.KusoAddon, ns string) (PITRStatus, error) {
	out := PITRStatus{Enabled: cr.PITREnabled(), State: pitr.StateOff, Windows: []pitr.Window{}}
	out.Reason = pitr.Unsupported(cr)
	out.Supported = out.Reason == ""
	var err error
	if out.Restore, err = pitr.RestoreStatus(ctx, h.Kube, ns, cr); err != nil {
		return out, err
	}
	if !out.Supported && !out.Enabled {
		return out, nil
	}
	if !out.Enabled {
		// Archived spans stay restorable after archiving is turned off, but
		// an instance without backup storage simply has none.
		if _, err := pitr.OpenStore(ctx, h.Kube, h.Namespace, cr); errors.Is(err, pitr.ErrNotConfigured) {
			return out, nil
		}
	}
	arch, v, err := pitr.Check(ctx, h.Kube, h.Namespace, ns, project, cr, time.Now())
	if err != nil {
		return out, err
	}
	out.State, out.Detail = v.State, v.Detail
	if !v.LastArchivedAt.IsZero() {
		out.LastArchivedAt = v.LastArchivedAt.UTC().Format(time.RFC3339)
	}
	out.Windows = arch.Windows()
	if n := len(out.Windows); n > 0 {
		out.Window = &out.Windows[n-1]
	}
	if t := arch.NewestBase(); !t.IsZero() {
		out.LastBaseBackupAt = t.UTC().Format(time.RFC3339)
	}
	return out, nil
}

func (h *BackupsHandler) GetPITR(w http.ResponseWriter, r *http.Request) {
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	ctx, cancel := backupCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	st, err := h.pitrStatus(ctx, project, cr, ns)
	if err != nil {
		h.Logger.Error("pitr: status", "addon", cr.Name, "err", err)
		writeErr(w, http.StatusBadGateway, "read recovery archive: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// SetPITRRequest turns continuous archiving on or off.
type SetPITRRequest struct {
	Enabled *bool `json:"enabled"`
}

func (h *BackupsHandler) SetPITR(w http.ResponseWriter, r *http.Request) {
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	var req SetPITRRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeErr(w, http.StatusBadRequest, "enabled required")
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	if *req.Enabled {
		if why := pitr.Unsupported(cr); why != "" {
			writeErr(w, http.StatusBadRequest, why)
			return
		}
		if _, err := pitr.OpenStore(ctx, h.Kube, h.Namespace, cr); err != nil {
			if errors.Is(err, pitr.ErrNotConfigured) {
				writeErr(w, http.StatusPreconditionFailed, "backups not configured: set backup storage first (Settings → Backups)")
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		present, err := h.Kube.BackupSecretPresent(ctx, ns, project)
		if err == nil && !present {
			err = h.mirrorBackupSecret(ctx, ns)
		}
		if err != nil {
			h.Logger.Error("pitr: backup credential in project namespace", "ns", ns, "err", err)
			writeErr(w, http.StatusBadGateway, "backup storage credential: "+err.Error())
			return
		}
	}
	svc := h.Addons
	if svc == nil {
		svc = addons.New(h.Kube, h.Namespace)
	}
	updated, err := svc.SetPITR(ctx, project, addon, *req.Enabled)
	if err != nil {
		switch {
		case errors.Is(err, addons.ErrNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, addons.ErrInvalid):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, addons.ErrConflict):
			writeErr(w, http.StatusConflict, err.Error())
		default:
			h.Logger.Error("pitr: set", "addon", cr.Name, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
		}
		return
	}
	if h.Audit != nil {
		action, sev := "addon.pitr_enable", "info"
		if !*req.Enabled {
			action, sev = "addon.pitr_disable", "warn"
		}
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: sev, Action: action, Pipeline: project, App: addon,
			Resource: "kusoaddon", Message: fmt.Sprintf("point-in-time recovery enabled=%t on %s", *req.Enabled, cr.Name)})
	}
	st, err := h.pitrStatus(ctx, project, updated, ns)
	if err != nil {
		// The change is saved; only the readback failed.
		st = PITRStatus{Enabled: *req.Enabled, Supported: true, State: pitr.StateStarting, Windows: []pitr.Window{}}
		if !*req.Enabled {
			st.State = pitr.StateOff
		}
	}
	writeJSON(w, http.StatusOK, st)
}

// PITRRestoreRequest names when to restore to and the new addon to create.
type PITRRestoreRequest struct {
	TargetTime string `json:"targetTime"`
	Into       string `json:"into"`
}

// RestorePITR creates a new addon holding the source's data as it was at
// targetTime. The source is never written to.
func (h *BackupsHandler) RestorePITR(w http.ResponseWriter, r *http.Request) {
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	var req PITRRestoreRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.TargetTime == "" || req.Into == "" {
		writeErr(w, http.StatusBadRequest, "targetTime and into required")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	// Same bar as restoring a dump: a write that returns no data.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	target, err := time.Parse(time.RFC3339, req.TargetTime)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "targetTime must be RFC 3339, e.g. 2026-11-30T14:32:07Z")
		return
	}
	if why := pitr.Unsupported(cr); why != "" {
		writeErr(w, http.StatusBadRequest, why)
		return
	}
	store, err := pitr.OpenStore(ctx, h.Kube, h.Namespace, cr)
	if err != nil {
		if errors.Is(err, pitr.ErrNotConfigured) {
			writeErr(w, http.StatusPreconditionFailed, "backups not configured: set backup storage first (Settings → Backups)")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	// Until the new addon exists, the archive is read with nothing in the
	// cluster saying so: PurgePITR's lock keeps it from deleting under us.
	release, ok := h.beginAddonOp(ctx, w, ns, cr.Name, addonop.PITR)
	if !ok {
		return
	}
	defer release()
	arch, err := store.LoadAddon(ctx, project, cr)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "read recovery archive: "+err.Error())
		return
	}
	prefix := pitr.Prefix(project, cr.Name)
	gen, base, err := arch.Pick(target)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if base.PGMajor != pitr.Major(cr) {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("the archive at that time is Postgres %d, this addon runs %d", base.PGMajor, pitr.Major(cr)))
		return
	}
	if err := store.CheckChain(ctx, prefix, gen, base, target); err != nil {
		if errors.Is(err, pitr.ErrMissingWAL) {
			writeErr(w, http.StatusConflict, err.Error()+"; that time can't be restored")
			return
		}
		writeErr(w, http.StatusBadGateway, "check recovery archive: "+err.Error())
		return
	}
	stage, err := store.StagingBytes(ctx, prefix, gen, base, target)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "check recovery archive: "+err.Error())
		return
	}
	keySecret := backup.KeySecretName(cr.Name)
	if key, err := h.readBackupKey(ctx, ns, keySecret); err != nil || key == "" {
		writeErr(w, http.StatusConflict, "the addon's backup encryption key ("+keySecret+") is missing, so its archive can't be read")
		return
	}
	s3Secret, err := h.restoreBackupSecret(ctx, ns, project, false)
	if err == nil && ns != h.Namespace && s3Secret == backupSecretName {
		err = h.mirrorBackupSecret(ctx, ns)
	}
	if err != nil {
		h.Logger.Error("pitr: restore credential", "ns", ns, "err", err)
		writeErr(w, http.StatusBadGateway, "backup storage credential: "+err.Error())
		return
	}
	svc := h.Addons
	if svc == nil {
		svc = addons.New(h.Kube, h.Namespace)
	}
	ts := target.UTC().Format(pitr.TimeFormat)
	created, err := svc.AddRestored(ctx, project, req.Into, cr, kube.KusoAddonRestoreFrom{
		ID:          fmt.Sprintf("%s-%d", cr.Name, time.Now().UnixNano()),
		SourceAddon: cr.Name,
		Prefix:      prefix,
		Generation:  gen.ID,
		Base:        base.Stamp,
		TargetTime:  ts,
		Bucket:      cr.BackupBucket(""),
		Image:       backup.Image(),
		KeySecret:   keySecret,
		S3Secret:    s3Secret,
	}, stage)
	if err != nil {
		switch {
		case errors.Is(err, addons.ErrInvalid):
			writeErr(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, addons.ErrConflict):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, addons.ErrNotFound):
			writeErr(w, http.StatusNotFound, err.Error())
		default:
			h.Logger.Error("pitr: create restored addon", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
		}
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "warn", Action: "addon.pitr_restore", Pipeline: project, App: req.Into,
			Resource: "kusoaddon", Message: fmt.Sprintf("restoring %s to %s into new addon %s (base %s/%s)", cr.Name, ts, created.Name, gen.ID, base.Stamp)})
	}
	writeJSON(w, http.StatusCreated, map[string]string{
		"addon": addons.ShortName(project, created.Name), "targetTime": target.UTC().Format(time.RFC3339Nano), "phase": pitr.RestoreRunning,
	})
}

// PurgePITR deletes the archive left behind after archiving was turned off.
func (h *BackupsHandler) PurgePITR(w http.ResponseWriter, r *http.Request) {
	project, addon := chi.URLParam(r, "project"), chi.URLParam(r, "addon")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	// Destroys the only copies of past data, like deleting an addon with it.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleAdmin) {
		return
	}
	if r.URL.Query().Get("confirm") != addon {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("this deletes every base backup and WAL segment archived for %q: pass ?confirm=%s to acknowledge", addon, addon))
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	// Held for the whole purge: SetPITR and RestorePITR take the same lock,
	// so neither can turn archiving back on or start reading the archive
	// between the checks below and the delete.
	ctx, release, ok := h.keepAddonOp(ctx, w, ns, cr.Name, addonop.PITR)
	if !ok {
		return
	}
	defer release()
	if cr, err = h.Kube.GetKusoAddon(ctx, ns, cr.Name); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if cr.PITREnabled() {
		writeErr(w, http.StatusConflict, "point-in-time recovery is on; its retention prunes the archive. Turn it off first to delete everything")
		return
	}
	if gone, err := pitr.ArchiverGone(ctx, h.Kube, ns, cr.Name); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	} else if !gone {
		writeErr(w, http.StatusConflict, "the archiver is still shutting down; retry in a minute")
		return
	}
	prefix := pitr.Prefix(project, cr.Name)
	// Live, not the informer: a restore created on another replica a moment
	// ago may not be in this one's cache yet.
	list, err := addonop.For(h.Kube).Addons.InProject(ctx, ns, project)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "list addons: "+err.Error())
		return
	}
	for i := range list {
		if rf := list[i].Spec.RestoreFrom; rf != nil && rf.Prefix == prefix && !rf.Finished {
			writeErr(w, http.StatusConflict, list[i].Name+" is still being restored from this archive")
			return
		}
	}
	store, err := pitr.OpenStore(ctx, h.Kube, h.Namespace, cr)
	if err != nil {
		if errors.Is(err, pitr.ErrNotConfigured) {
			writeErr(w, http.StatusPreconditionFailed, "backups not configured: there is no archive to delete")
			return
		}
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	purged, err := store.PurgeAddon(ctx, project, cr)
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{User: auditUser(ctx), Severity: "warn", Action: "addon.pitr_purge", Pipeline: project, App: addon,
			Resource: "kusoaddon", Message: fmt.Sprintf("deleted %d archived objects (%d bytes) of %s, err=%v", purged.Objects, purged.Bytes, cr.Name, err)})
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("%d objects deleted, then: %s", purged.Objects, err.Error()))
		return
	}
	writeJSON(w, http.StatusOK, purged)
}
