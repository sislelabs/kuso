package handlers

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/backuphealth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

// Service volume backups. ?env= (or "env" in a body) picks the env, default
// production: every env has its own disks.

// volumeS3 is what the volume routes need of the bucket.
type volumeS3 interface {
	s3.ListObjectsV2APIClient
	s3ObjectReader
	s3ObjectHeader
}

func (h *BackupsHandler) volumeStore(ctx context.Context) (volumeS3, string, error) {
	if h.testStore != nil {
		return h.testStore, "b", nil
	}
	return h.s3Client(ctx)
}

func (h *BackupsHandler) mountVolumeBackups(r chi.Router) {
	const base = "/api/projects/{project}/services/{service}/volumes"
	r.Get(base+"/backups", h.VolumeBackupStatus)
	r.Get(base+"/{volume}/backups", h.ListVolumeBackups)
	r.Post(base+"/{volume}/backups/run", h.RunVolumeBackup)
	r.Post(base+"/{volume}/backups/restore", h.RestoreVolumeBackup)
	r.Get(base+"/{volume}/backups/jobs/{job}", h.VolumeBackupJob)
	r.Get(base+"/{volume}/backups/object", h.DownloadVolumeBackup)
}

// VolumeBackupObject is one stored backup of a volume.
type VolumeBackupObject struct {
	Key  string    `json:"key"`
	Size int64     `json:"size"`
	When time.Time `json:"when"`
	// Kind is scheduled, manual or pre-restore.
	Kind string `json:"kind"`
	// Consistency is stable (nothing changed during the copy) or changed;
	// "" when the manifest wasn't read (only the newest rows' are).
	Consistency string `json:"consistency,omitempty"`
	Stopped     bool   `json:"stopped,omitempty"`
}

// VolumeBackupJobStatus is the state of one backup or restore Job.
type VolumeBackupJobStatus struct {
	Job    string `json:"job"`
	Kind   string `json:"kind"`
	Volume string `json:"volume"`
	// Phase: Stopping (waiting for the service to stop), Running, Succeeded
	// or Failed.
	Phase   string `json:"phase"`
	Key     string `json:"key,omitempty"`
	Into    string `json:"into,omitempty"`
	Message string `json:"message,omitempty"`
}

// volumeTarget resolves and authorizes the volume a request names. It writes
// the error itself and returns ok=false.
func (h *BackupsHandler) volumeTarget(ctx context.Context, w http.ResponseWriter, r *http.Request, role db.ProjectRole, env string) (volbackup.Target, bool) {
	project, service, volume := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "volume")
	if !requireProjectAccess(ctx, w, h.DB, project, role) {
		return volbackup.Target{}, false
	}
	e, err := h.resolveVolumeEnv(ctx, project, service, env)
	if err != nil {
		if errors.Is(err, kube.ErrEnvNotFound) {
			writeErr(w, http.StatusNotFound, "environment not found")
		} else {
			h.Logger.Error("volume backup: resolve env", "project", project, "service", service, "err", err)
			writeErr(w, http.StatusBadGateway, "resolve environment")
		}
		return volbackup.Target{}, false
	}
	// A volume taken out of the spec keeps its backups, so only the shape of
	// the name is checked here.
	if volume != "" && len(validation.IsDNS1123Label(volume)) > 0 {
		writeErr(w, http.StatusBadRequest, "invalid volume name")
		return volbackup.Target{}, false
	}
	return volbackup.Target{Project: project, Env: e, Volume: volume}, true
}

func (h *BackupsHandler) resolveVolumeEnv(ctx context.Context, project, service, env string) (*kube.KusoEnvironment, error) {
	return h.Kube.ResolveServiceEnv(ctx, h.projectNamespace(ctx, project), project, service, env)
}

func (h *BackupsHandler) projectNamespace(ctx context.Context, project string) string {
	svc := h.Addons
	if svc == nil {
		svc = addons.New(h.Kube, h.Namespace)
	}
	return svc.NamespaceFor(ctx, project)
}

func specVolume(e *kube.KusoEnvironment, name string) *kube.KusoVolume {
	for i := range e.Spec.Volumes {
		if e.Spec.Volumes[i].Name == name {
			return &e.Spec.Volumes[i]
		}
	}
	return nil
}

// volumeOwnership is addonBackupOwnership for an env's volume prefix.
func (h *BackupsHandler) volumeOwnership(ctx context.Context, cli s3ObjectReader, bucket string, t volbackup.Target) backupOwnership {
	prefix := backup.VolumeEnvPrefix(t.Project, t.Env.Name)
	marker, err := readBackupOwner(ctx, cli, bucket, prefix)
	if err != nil {
		h.Logger.Warn("volume backup: read owner marker; showing only objects newer than the environment", "prefix", prefix, "err", err)
	}
	return ownershipFor(t.Env.CreationTimestamp.Time, string(t.Env.UID), marker)
}

func volumeBackupKind(name string) string {
	switch {
	case strings.HasSuffix(name, backup.VolumeSuffixManual+".tar.gz"):
		return "manual"
	case strings.HasSuffix(name, backup.VolumeSuffixPreRestore+".tar.gz"):
		return "pre-restore"
	}
	return "scheduled"
}

// listVolumeBackups lists the finished backups under prefix, newest first,
// and how many there are. An archive without its manifest is a run that
// failed or is still going.
func listVolumeBackups(ctx context.Context, cli s3.ListObjectsV2APIClient, bucket, prefix string, limit int, own backupOwnership) ([]VolumeBackupObject, int, error) {
	var items []VolumeBackupObject
	manifests := map[string]bool{}
	p := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, 0, err
		}
		for _, o := range page.Contents {
			key := aws.ToString(o.Key)
			if isManifestKey(key) {
				manifests[strings.TrimSuffix(key, ".manifest.json")] = true
				continue
			}
			if !strings.HasSuffix(key, ".tar.gz") {
				continue
			}
			when := backupObjectTime(prefix, key, aws.ToTime(o.LastModified))
			if !own.owns(when) {
				continue
			}
			items = append(items, VolumeBackupObject{Key: key, Size: aws.ToInt64(o.Size), When: when, Kind: volumeBackupKind(key)})
		}
	}
	done := make([]VolumeBackupObject, 0, len(items))
	for _, it := range items {
		if manifests[it.Key] {
			done = append(done, it)
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].Key > done[j].Key })
	total := len(done)
	if len(done) > limit {
		done = done[:limit]
	}
	return done, total, nil
}

// consistencyRows is how many of the newest rows get their manifest read.
const consistencyRows = 20

func readVolumeConsistency(ctx context.Context, cli s3ObjectReader, bucket string, items []VolumeBackupObject) {
	var wg sync.WaitGroup
	for i := range items[:min(len(items), consistencyRows)] {
		wg.Add(1)
		go func(it *VolumeBackupObject) {
			defer wg.Done()
			out, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(it.Key + ".manifest.json")})
			if err != nil {
				return
			}
			defer out.Body.Close()
			var m struct {
				Consistency string `json:"consistency"`
				Stopped     bool   `json:"stopped"`
			}
			if json.NewDecoder(io.LimitReader(out.Body, 64*1024)).Decode(&m) == nil {
				it.Consistency, it.Stopped = m.Consistency, m.Stopped
			}
		}(&items[i])
	}
	wg.Wait()
}

// VolumeBackupStatus is GET .../volumes/backups: what each of the env's
// volumes has, and whether it works.
func (h *BackupsHandler) VolumeBackupStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := backupCtx(r)
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleViewer, r.URL.Query().Get("env"))
	if !ok {
		return
	}
	items, complete := backuphealth.EnvVolumes(ctx, h.Kube, t.Project, t.Env)
	if !complete {
		writeErr(w, http.StatusBadGateway, "could not read the state of every volume's backups; try again")
		return
	}
	configured, err := h.Kube.BackupSecretPresent(ctx, t.Env.Namespace, t.Project)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "read backup settings: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"environment":       t.Env.Name,
		"production":        kube.IsProductionEnv(t.Env),
		"storageConfigured": configured,
		"volumes":           items,
	})
}

// ListVolumeBackups is GET .../volumes/{volume}/backups.
func (h *BackupsHandler) ListVolumeBackups(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := backupCtx(r)
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleViewer, r.URL.Query().Get("env"))
	if !ok {
		return
	}
	cli, bucket, err := h.volumeStore(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	items, total, err := listVolumeBackups(ctx, cli, bucket, backup.VolumePrefix(t.Project, t.Env.Name, t.Volume), backupListLimit, h.volumeOwnership(ctx, cli, bucket, t))
	if err != nil {
		h.Logger.Error("volume backup: list", "err", err)
		writeErr(w, http.StatusBadGateway, "list failed: "+err.Error())
		return
	}
	readVolumeConsistency(ctx, cli, bucket, items)
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, items)
}

// activeVolumeJob returns an unfinished backup or restore Job of this env's
// volume ("" volume = any volume of the env).
func (h *BackupsHandler) activeVolumeJob(ctx context.Context, t volbackup.Target, role, volume string) (*batchv1.Job, error) {
	jobs, err := h.Kube.Clientset.BatchV1().Jobs(t.Env.Namespace).List(ctx, metav1.ListOptions{
		LabelSelector: volbackup.LabelRole + "=" + role + "," + volbackup.LabelEnv + "=" + t.Env.Name,
	})
	if err != nil {
		return nil, fmt.Errorf("list volume jobs: %w", err)
	}
	for i := range jobs.Items {
		j := &jobs.Items[i]
		if !jobFinished(j) && j.DeletionTimestamp == nil && (volume == "" || j.Labels[volbackup.LabelVolume] == volume) {
			return j, nil
		}
	}
	return nil, nil
}

// prepareVolumeJob makes sure the bucket Secret and the key are beside the
// Job. It writes the error itself.
func (h *BackupsHandler) prepareVolumeJob(ctx context.Context, w http.ResponseWriter, t volbackup.Target) (s3Secret string, ok bool) {
	s3Secret, err := volbackup.S3Secret(ctx, h.Kube, t.Env.Namespace, t.Project)
	if err == nil && s3Secret == backupSecretName {
		if t.Env.Namespace != h.Namespace {
			err = h.mirrorBackupSecret(ctx, t.Env.Namespace)
		} else if _, gerr := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{}); gerr != nil {
			err = gerr
			if apierrors.IsNotFound(gerr) {
				err = fmt.Errorf("%w: %s", addons.ErrNotFound, backupSecretName)
			}
		}
	}
	if err == nil {
		err = volbackup.EnsureKey(ctx, h.Kube, t)
	}
	if err != nil {
		if errors.Is(err, addons.ErrNotFound) {
			writeErr(w, http.StatusPreconditionFailed, "backups not configured: an instance admin has to set backup storage first (kuso backup settings set)")
			return "", false
		}
		h.Logger.Error("volume backup: prepare job", "env", t.Env.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return "", false
	}
	return s3Secret, true
}

// RunVolumeBackupRequest starts a backup now.
type RunVolumeBackupRequest struct {
	Env string `json:"env,omitempty"`
	// Stop the service during the copy. Unset: the volume's own setting.
	Stop *bool `json:"stop,omitempty"`
}

// RunVolumeBackup is POST .../volumes/{volume}/backups/run. It needs no
// schedule, and works for a sleeping or stopped service.
func (h *BackupsHandler) RunVolumeBackup(w http.ResponseWriter, r *http.Request) {
	var req RunVolumeBackupRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeErr(w, http.StatusBadRequest, "invalid body")
			return
		}
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleEditor, req.Env)
	if !ok {
		return
	}
	v := specVolume(t.Env, t.Volume)
	if v == nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("%s has no volume %q", t.Env.Name, t.Volume))
		return
	}
	pvc, err := h.Kube.Clientset.CoreV1().PersistentVolumeClaims(t.Env.Namespace).Get(ctx, t.PVC(), metav1.GetOptions{})
	if apierrors.IsNotFound(err) || (err == nil && pvc.Status.Phase != corev1.ClaimBound) {
		writeErr(w, http.StatusConflict, "the volume has no disk yet; it is created when the service first runs")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, "read volume: "+err.Error())
		return
	}
	release, ok := h.claimRestore(ctx, w, t.Env.Namespace, t.Env.Name)
	if !ok {
		return
	}
	defer release()
	if running, err := h.activeVolumeJob(ctx, t, volbackup.RoleRestore, t.Volume); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	} else if running != nil {
		writeErr(w, http.StatusConflict, "restore "+running.Name+" is still running on this volume")
		return
	}
	if running, err := h.activeVolumeJob(ctx, t, volbackup.RoleBackup, t.Volume); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	} else if running != nil {
		writeErr(w, http.StatusConflict, "backup "+running.Name+" of this volume is still running")
		return
	}
	s3Secret, ok := h.prepareVolumeJob(ctx, w, t)
	if !ok {
		return
	}
	stop := v.Backup != nil && v.Backup.StopDuring
	if req.Stop != nil {
		stop = *req.Stop
	}
	// An env without a schedule can still ask to be stopped; a
	// ReadWriteOncePod disk can't be read any other way.
	if v.AccessMode == "ReadWriteOncePod" && !stop {
		writeErr(w, http.StatusBadRequest, "this volume is ReadWriteOncePod, so it can only be read while the service is stopped; set stop")
		return
	}
	place, err := volbackup.LivePlacement(ctx, h.Kube, t, !stop)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	job := volbackup.ManualJob(t, volbackup.BackupOptions{S3Secret: s3Secret, Stop: stop, Placement: place}, time.Now())
	created, err := h.Kube.Clientset.BatchV1().Jobs(t.Env.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			writeErr(w, http.StatusConflict, "a backup of this volume was started this second")
			return
		}
		h.Logger.Error("volume backup: create job", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.auditVolume(ctx, t, "info", "volume.backup_run", fmt.Sprintf("backup of volume %s of %s started job=%s stop=%t", t.Volume, t.Env.Name, created.Name, stop))
	writeJSON(w, http.StatusAccepted, map[string]any{"job": created.Name, "stops": stop})
}

// RestoreVolumeRequest restores one backup of the volume.
type RestoreVolumeRequest struct {
	Env string `json:"env,omitempty"`
	Key string `json:"key"`
	// Into creates a new volume with this name and restores there. Empty
	// replaces the volume's files, with the service stopped.
	Into string `json:"into,omitempty"`
	// Confirm must echo the volume name for an in-place restore.
	Confirm string `json:"confirm,omitempty"`
	// SkipSnapshot restores in place without saving the current files first.
	SkipSnapshot bool `json:"skipSnapshot,omitempty"`
	// SizeGi of the new volume; default the original's.
	SizeGi int `json:"sizeGi,omitempty"`
}

// RestoreVolumeBackup is POST .../volumes/{volume}/backups/restore.
func (h *BackupsHandler) RestoreVolumeBackup(w http.ResponseWriter, r *http.Request) {
	var req RestoreVolumeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Key == "" {
		writeErr(w, http.StatusBadRequest, "key required")
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleEditor, req.Env)
	if !ok {
		return
	}
	prefix := backup.VolumePrefix(t.Project, t.Env.Name, t.Volume)
	if !backupKeyOwned(prefix, req.Key) || strings.Contains(strings.TrimPrefix(req.Key, prefix), "/") || !strings.HasSuffix(req.Key, ".tar.gz") {
		writeErr(w, http.StatusBadRequest, "key is not a backup of this volume")
		return
	}
	v := specVolume(t.Env, t.Volume)
	inPlace := req.Into == ""
	switch {
	case inPlace && v == nil:
		writeErr(w, http.StatusConflict, fmt.Sprintf("%s no longer has volume %q; restore into a new one with \"into\"", t.Env.Name, t.Volume))
		return
	case inPlace && req.Confirm != t.Volume:
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("this replaces every file in volume %q and stops the service while it runs: set \"confirm\":%q to acknowledge, or \"into\" to restore into a new volume", t.Volume, t.Volume))
		return
	case !inPlace && len(validation.IsDNS1123Label(req.Into)) > 0:
		writeErr(w, http.StatusBadRequest, "into: lowercase letters, digits and dashes (max 63)")
		return
	case !inPlace && specVolume(t.Env, req.Into) != nil:
		writeErr(w, http.StatusConflict, fmt.Sprintf("volume %q is in use; pick a name that isn't", req.Into))
		return
	case req.SizeGi < 0:
		writeErr(w, http.StatusBadRequest, "sizeGi must be >= 0")
		return
	}
	if code, msg := h.volumeKeyOwned(ctx, t, prefix, req.Key); code != 0 {
		writeErr(w, code, msg)
		return
	}
	release, ok := h.claimRestore(ctx, w, t.Env.Namespace, t.Env.Name)
	if !ok {
		return
	}
	defer release()
	if running, err := h.activeVolumeJob(ctx, t, volbackup.RoleRestore, ""); err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	} else if running != nil {
		writeErr(w, http.StatusConflict, "restore "+running.Name+" is still running in this environment; wait for it to finish")
		return
	}
	if inPlace {
		if running, err := h.activeVolumeJob(ctx, t, volbackup.RoleBackup, t.Volume); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		} else if running != nil {
			writeErr(w, http.StatusConflict, "backup "+running.Name+" of this volume is still running; wait for it to finish")
			return
		}
	}
	s3Secret, ok := h.prepareVolumeJob(ctx, w, t)
	if !ok {
		return
	}
	place, err := volbackup.LivePlacement(ctx, h.Kube, t, false)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if !inPlace {
		// Beside the env's other disks: a node-local volume made on another
		// node could never be mounted together with them.
		if place.Node, err = volbackup.VolumeNode(ctx, h.Kube, t); err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if code, msg := h.createRestoreVolume(ctx, t, v, req); code != 0 {
			writeErr(w, code, msg)
			return
		}
	}
	job := volbackup.RestoreJob(t, volbackup.RestoreOptions{
		S3Secret: s3Secret, Key: req.Key, Into: req.Into, Snapshot: !req.SkipSnapshot, Placement: place,
	}, time.Now())
	created, err := h.Kube.Clientset.BatchV1().Jobs(t.Env.Namespace).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		h.Logger.Error("volume backup: create restore job", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	dest := "in place (service stopped)"
	if !inPlace {
		dest = "into new volume " + req.Into
	}
	h.auditVolume(ctx, t, "warn", "volume.restore", fmt.Sprintf("restore of %s %s, env %s job=%s snapshot=%t", req.Key, dest, t.Env.Name, created.Name, inPlace && !req.SkipSnapshot))
	writeJSON(w, http.StatusCreated, map[string]any{"job": created.Name, "into": req.Into, "stops": inPlace})
}

// volumeKeyOwned refuses a backup of an earlier env of the same name, and one
// that doesn't exist.
func (h *BackupsHandler) volumeKeyOwned(ctx context.Context, t volbackup.Target, prefix, key string) (int, string) {
	cli, bucket, err := h.volumeStore(ctx)
	if err != nil {
		return http.StatusServiceUnavailable, err.Error()
	}
	if _, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
		if isS3NotFound(err) {
			return http.StatusNotFound, "backup not found"
		}
		return http.StatusBadGateway, "stat backup: " + err.Error()
	}
	taken, err := backupKeyTime(ctx, cli, bucket, prefix, key)
	if err != nil {
		return http.StatusBadGateway, "stat backup: " + err.Error()
	}
	if !h.volumeOwnership(ctx, cli, bucket, t).owns(taken) {
		return http.StatusBadRequest, "backup belongs to a previous environment of the same name; an instance admin can adopt it (POST /api/admin/backups/adopt)"
	}
	return 0, ""
}

const annRestoredVolume = "kuso.sislelabs.com/restored-from"

// createRestoreVolume makes the claim a restore fills. It carries the env
// release's Helm ownership, so adding a volume of this name to the service
// adopts it instead of failing the release. A claim left by an earlier
// restore that nothing uses yet is filled again.
func (h *BackupsHandler) createRestoreVolume(ctx context.Context, t volbackup.Target, v *kube.KusoVolume, req RestoreVolumeRequest) (int, string) {
	claims := h.Kube.Clientset.CoreV1().PersistentVolumeClaims(t.Env.Namespace)
	name := volbackup.PVCName(t.Env.Name, req.Into)
	if cur, err := claims.Get(ctx, name, metav1.GetOptions{}); err == nil {
		if cur.Annotations[annRestoredVolume] == "" {
			return http.StatusConflict, fmt.Sprintf("a disk named %s already exists (a removed volume keeps its disk); pick another name", name)
		}
		// Env "E" volume "x-y" and env "E-x" volume "y" share a PVC name.
		if cur.Labels["app.kubernetes.io/instance"] != t.Env.Name || cur.Labels[kube.LabelProject] != t.Project || cur.Labels[volbackup.LabelVolume] != req.Into {
			return http.StatusConflict, fmt.Sprintf("a disk named %s already belongs to another environment; pick another name", name)
		}
		user, err := podMounting(ctx, h.Kube.Clientset, t.Env.Namespace, name)
		if err != nil {
			return http.StatusBadGateway, "read pods: " + err.Error()
		}
		if user != "" {
			return http.StatusConflict, fmt.Sprintf("disk %s is in use by pod %s; pick another name", name, user)
		}
		return 0, ""
	} else if !apierrors.IsNotFound(err) {
		return http.StatusBadGateway, "read volume: " + err.Error()
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: t.Env.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":       "kusoenvironment",
				"app.kubernetes.io/instance":   t.Env.Name,
				"app.kubernetes.io/managed-by": "Helm",
				kube.LabelProject:              t.Project,
				kube.LabelService:              t.Env.Spec.Service,
				volbackup.LabelVolume:          req.Into,
			},
			Annotations: map[string]string{
				annRestoredVolume:                req.Key,
				"helm.sh/resource-policy":        "keep",
				"meta.helm.sh/release-name":      t.Env.Name,
				"meta.helm.sh/release-namespace": t.Env.Namespace,
			},
		},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
	}
	size := resource.MustParse("1Gi")
	if src, err := claims.Get(ctx, t.PVC(), metav1.GetOptions{}); err == nil {
		size = src.Spec.Resources.Requests[corev1.ResourceStorage]
		pvc.Spec.StorageClassName = src.Spec.StorageClassName
		if len(src.Spec.AccessModes) > 0 {
			pvc.Spec.AccessModes = src.Spec.AccessModes[:1]
		}
	} else if !apierrors.IsNotFound(err) {
		return http.StatusBadGateway, "read volume: " + err.Error()
	} else if v != nil {
		size = resource.MustParse(fmt.Sprintf("%dGi", max(1, v.SizeGi)))
		if v.StorageClass != "" {
			pvc.Spec.StorageClassName = &v.StorageClass
		}
	} else if req.SizeGi == 0 {
		return http.StatusBadRequest, "the original disk is gone, so its size is unknown: set sizeGi"
	}
	if req.SizeGi > 0 {
		size = resource.MustParse(fmt.Sprintf("%dGi", req.SizeGi))
	}
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: size}
	if _, err := claims.Create(ctx, pvc, metav1.CreateOptions{}); err != nil {
		h.Logger.Error("volume backup: create volume", "pvc", name, "err", err)
		return http.StatusBadGateway, "create volume: " + err.Error()
	}
	return 0, ""
}

// podMounting names a pod that has the claim mounted or is about to.
func podMounting(ctx context.Context, cs kubernetes.Interface, ns, claim string) (string, error) {
	pods, err := cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", err
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		for _, v := range p.Spec.Volumes {
			if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == claim {
				return p.Name, nil
			}
		}
	}
	return "", nil
}

// VolumeBackupJob is GET .../volumes/{volume}/backups/jobs/{job}.
func (h *BackupsHandler) VolumeBackupJob(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := backupCtx(r)
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleViewer, r.URL.Query().Get("env"))
	if !ok {
		return
	}
	job, err := h.Kube.Clientset.BatchV1().Jobs(t.Env.Namespace).Get(ctx, chi.URLParam(r, "job"), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		writeErr(w, http.StatusBadGateway, "read job: "+err.Error())
		return
	}
	if err != nil || job.Labels[volbackup.LabelEnv] != t.Env.Name || job.Labels[volbackup.LabelVolume] != t.Volume ||
		(job.Labels[volbackup.LabelRole] != volbackup.RoleBackup && job.Labels[volbackup.LabelRole] != volbackup.RoleRestore) {
		writeErr(w, http.StatusNotFound, "job not found. A job whose service did not stop in time is removed without running, and finished jobs are removed after 7 days")
		return
	}
	st := VolumeBackupJobStatus{
		Job: job.Name, Kind: job.Labels[volbackup.LabelKind], Volume: t.Volume,
		Key: volbackup.JobKey(job), Into: volbackup.JobInto(job), Phase: drillPhase(job),
	}
	if st.Phase == "Running" && job.Spec.Suspend != nil && *job.Spec.Suspend {
		st.Phase = "Stopping"
	}
	if st.Phase == "Failed" {
		st.Message = h.volumeJobError(ctx, t.Env.Namespace, job.Name)
	}
	writeJSON(w, http.StatusOK, st)
}

// volumeJobError is the last ERROR line of the Job's pod, whichever of its
// containers failed.
func (h *BackupsHandler) volumeJobError(ctx context.Context, ns, job string) string {
	fallback := "the job failed; see the log of Job " + job
	pods, err := h.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil || len(pods.Items) == 0 {
		return fallback
	}
	tail := int64(100)
	for _, c := range []string{"restore", "backup", "snapshot"} {
		raw, err := h.Kube.Clientset.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{Container: c, TailLines: &tail}).DoRaw(ctx)
		if err != nil {
			continue
		}
		lines := strings.Split(string(raw), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			if msg, ok := strings.CutPrefix(lines[i], "ERROR: "); ok {
				return msg
			}
		}
	}
	return fallback
}

// DownloadVolumeBackup is GET .../volumes/{volume}/backups/object?key=…: the
// decrypted .tar.gz. A volume is the app's whole dataset, so it has the same
// admin gate as a database dump.
func (h *BackupsHandler) DownloadVolumeBackup(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	ctx, cancel := context.WithTimeout(r.Context(), dumpTimeout(r.URL.Query().Get("timeout")))
	defer cancel()
	t, ok := h.volumeTarget(ctx, w, r, db.ProjectRoleViewer, r.URL.Query().Get("env"))
	if !ok {
		return
	}
	if !callerCanReadSecrets(ctx, h.DB, t.Project) {
		writeErr(w, http.StatusForbidden, "forbidden: downloading a volume backup requires the admin role")
		return
	}
	prefix := backup.VolumePrefix(t.Project, t.Env.Name, t.Volume)
	if !backupKeyOwned(prefix, key) {
		writeErr(w, http.StatusBadRequest, "key is not a backup of this volume")
		return
	}
	if code, msg := h.volumeKeyOwned(ctx, t, prefix, key); code != 0 {
		writeErr(w, code, msg)
		return
	}
	cli, bucket, err := h.volumeStore(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		h.Logger.Error("volume backup: get object", "err", err)
		writeErr(w, http.StatusBadGateway, "get object failed: "+err.Error())
		return
	}
	defer out.Body.Close()
	pass, err := h.readBackupKey(ctx, t.Env.Namespace, backup.VolumeKeySecretName(t.Env.Name))
	if err == nil && pass == "" {
		err = backup.ErrEncryptedNoKey
	}
	if err != nil {
		h.Logger.Error("volume backup: download needs its key", "env", t.Env.Name, "err", err)
		writeErr(w, http.StatusInternalServerError, "the backup's key Secret "+backup.VolumeKeySecretName(t.Env.Name)+" is unavailable")
		return
	}
	plain, err := backup.NewDecryptReader(bufio.NewReaderSize(out.Body, 64*1024), pass)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "decrypt backup: "+err.Error())
		return
	}
	name := t.Env.Name + "-" + t.Volume + "-" + path.Base(key)
	h.auditVolume(ctx, t, "warn", "volume.backup_download", "volume backup "+key+" downloaded")
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(name)+`"`)
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, plain); err != nil {
		h.Logger.Error("volume backup: stream object", "key", key, "err", err)
	}
}

func (h *BackupsHandler) auditVolume(ctx context.Context, t volbackup.Target, severity, action, msg string) {
	if h.Audit == nil {
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: auditUser(ctx), Severity: severity, Action: action,
		Pipeline: t.Project, App: strings.TrimPrefix(t.Env.Spec.Service, t.Project+"-"), Resource: "volume", Message: msg,
	})
}
