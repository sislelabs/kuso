package handlers

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/snapshot"
)

// restoreImage runs psql with the control-plane DSN. Pinned by hack/release.sh.
const restoreImage = "postgres:16-alpine@sha256:e7642ac3e515e24afb33f63eb6a21f3326e4c0ae6110129f5ef206ee48502c93"

// BackupHandler exposes /api/admin/backup + /api/admin/restore.
//
// Backup: streams `pg_dump` of the metadata DB as gzipped SQL. The
// CLI wraps this and writes the bytes to a file. The kuso-server
// image bundles postgresql-client so pg_dump is on $PATH.
//
// Restore: accepts the same gzipped pg_dump shape and runs a one-
// shot Job that pipes it through psql against the live kuso-postgres.
// We use a Job rather than running psql in-process because:
//
//  1. The kuso-server holds an active *sql.DB pool against the same
//     database — running a destructive restore through that pool
//     would break in-flight requests.
//  2. The Job's pod can pull `postgres:16-alpine` cleanly without
//     bloating the kuso-server image with the full client tools
//     for a once-a-blue-moon op.
//
// On success the handler triggers a rolling restart of kuso-server so
// every replica drops its now-stale connection state.
type BackupHandler struct {
	DB        *db.DB
	Kube      *kube.Client
	Namespace string // kuso-server namespace, default "kuso"
	Audit     *audit.Service
	Logger    *slog.Logger

	// restoreLimitMu + restoreLimitTokens implement a simple per-
	// process rate limit on /api/admin/restore so a leaked admin
	// token can't spawn unbounded Jobs + Secrets. Bucket of 5,
	// refilled at 1/hour. Cluster-wide cap (not per-admin) is the
	// right granularity — a real restore is a once-per-incident op.
	restoreLimitMu     sync.Mutex
	restoreLimitTokens float64
	restoreLimitLast   time.Time

	healthOnce sync.Once
	healthSnap *snapshot.Cache[map[string]any]
}

// NewBackupHandler returns a configured handler. Kube + Namespace
// are needed for restore; backup works without them (in-process
// pg_dump). Pass nil Kube to disable the restore path.
func NewBackupHandler(database *db.DB, kc *kube.Client, namespace string, logger *slog.Logger) *BackupHandler {
	if namespace == "" {
		namespace = "kuso"
	}
	return &BackupHandler{DB: database, Kube: kc, Namespace: namespace, Logger: logger}
}

// takeRestoreToken returns true if the cluster-wide restore bucket
// has capacity. Burst of 5 (covers an admin retrying a flaky
// restore), refill 1/hour (real restores are rare incident ops).
// Returns false on quota exhaustion; caller responds 429.
func (h *BackupHandler) takeRestoreToken() bool {
	const cap = 5.0
	const refillPerSec = 1.0 / 3600.0
	h.restoreLimitMu.Lock()
	defer h.restoreLimitMu.Unlock()
	now := time.Now()
	if h.restoreLimitLast.IsZero() {
		h.restoreLimitTokens = cap
	} else {
		h.restoreLimitTokens += now.Sub(h.restoreLimitLast).Seconds() * refillPerSec
		if h.restoreLimitTokens > cap {
			h.restoreLimitTokens = cap
		}
	}
	h.restoreLimitLast = now
	if h.restoreLimitTokens < 1 {
		return false
	}
	h.restoreLimitTokens--
	return true
}

// Mount registers admin-only routes.
func (h *BackupHandler) Mount(r chi.Router) {
	if h == nil {
		return
	}
	r.Get("/api/admin/backup", h.Download)
	r.Post("/api/admin/restore", h.Upload)
	r.Get("/api/admin/restore/{jobName}", h.RestoreStatus)
	r.Get("/api/admin/backup-health", h.BackupHealth)
	r.Get("/api/admin/backup/keys", h.ExportBackupKeys)
	r.Get("/api/admin/backup/state", h.DownloadState)
	r.Post("/api/admin/restore/state", h.RestoreState)
	r.Post("/api/admin/backup/keys", h.ImportBackupKeys)
	r.Get("/api/admin/registry-backup", h.RegistryBackup)
	r.Put("/api/admin/registry-backup", h.PutRegistryBackup)
	r.Get("/api/admin/registry-backup/snapshots", h.RegistryBackupSnapshots)
	r.Post("/api/admin/registry-backup/run", h.RunRegistryBackup)
	r.Post("/api/admin/registry-backup/restore", h.RestoreRegistryBackup)
}

// Download streams `pg_dump --format=plain --no-owner --no-acl --clean
// --if-exists` as gzip. We invoke pg_dump in-process; the kuso-server
// image must bundle postgresql-client (Dockerfile dependency).
//
// Streaming so we don't buffer 50 GB of dump in memory on a big
// install. Failure semantics (502 before first byte, unterminated gzip
// + X-Kuso-Backup-Status trailer after) are streamGzipDump's.
func (h *BackupHandler) Download(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	dsn := h.dsnForPgTools()
	if dsn == "" {
		writeErr(w, http.StatusServiceUnavailable, "backup unavailable: no DSN resolved (kuso-postgres-conn Secret missing?)")
		return
	}
	timeout := dumpTimeout(r.URL.Query().Get("timeout"))
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()

	// Matched to the server's major: with several clients installed, the
	// PATH pg_dump is the newest, whose dump a PG16 control plane can't
	// restore.
	pgDump, err := pgDumpFor(ctx, dsn)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "backup failed: "+err.Error())
		return
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	cmd := exec.CommandContext(ctx, pgDump,
		"--format=plain", "--no-owner", "--no-acl", "--clean", "--if-exists",
		dsn,
	)
	streamGzipDump(h.Logger, w, cmd, fmt.Sprintf("kuso-backup-%s.sql.gz", stamp))
}

// Upload accepts a gzipped pg_dump and runs a one-shot Job to apply
// it. Returns 202 with the Job name; CLI polls
// /api/admin/restore/{jobName} for status. On success the kuso-server
// rollout fires automatically.
func (h *BackupHandler) Upload(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "restore unavailable: no kube client")
		return
	}
	// Cluster-wide rate limit: 5 burst, 1/hour refill. Without this,
	// a leaked admin token can spawn unbounded restore Jobs + 900 KiB
	// dump Secrets that leak etcd until either they hit the Job's
	// TTL (7 days for failed) or an admin manually cleans up.
	if !h.takeRestoreToken() {
		writeErr(w, http.StatusTooManyRequests, "restore rate limit exceeded — wait a few minutes between restores")

		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(restoreUploadWindow))
	// Only the first secretRestoreMax+1 bytes are held in memory; a larger
	// dump is spooled to disk and staged in the backup bucket.
	src, status, msg := h.controlPlaneRestoreReader(r)
	if status != 0 {
		writeErr(w, status, msg)
		return
	}
	body, err := io.ReadAll(io.LimitReader(src, secretRestoreMax+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	if len(body) < 32 {
		writeErr(w, http.StatusBadRequest, "empty or truncated dump")
		return
	}
	if len(body) > secretRestoreMax {
		h.restoreViaS3(w, r, body, src)
		return
	}

	stamp := time.Now().UTC().Format("20060102t150405z")
	jobName := "kuso-restore-" + stamp
	secretName := "kuso-restore-data-" + stamp

	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()

	// The Job first: the Secret is owned by it from the start, so the dump
	// never outlives it. The pod waits for its volume until the Secret exists.
	job, err := h.createRestoreJob(ctx, jobName, secretName)
	if err != nil {
		h.Logger.Error("restore: create job", "err", err)
		writeErr(w, http.StatusInternalServerError, "create job: "+err.Error())
		return
	}
	if err := h.createRestoreSecret(ctx, secretName, body, job); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		bg := metav1.DeletePropagationBackground
		if cerr := h.Kube.Clientset.BatchV1().Jobs(h.Namespace).Delete(cleanupCtx, jobName, metav1.DeleteOptions{PropagationPolicy: &bg}); cerr != nil {
			h.Logger.Warn("restore: delete job after secret-create failure", "job", jobName, "err", cerr)
		}
		h.Logger.Error("restore: create secret", "err", err)
		writeErr(w, http.StatusInternalServerError, "create secret: "+err.Error())
		return
	}

	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "critical",
		Action:   "controlplane.restore",
		Resource: "kuso-postgres",
		Message:  fmt.Sprintf("control-plane restore started (job %s, %d bytes)", jobName, len(body)),
	})
	writeJSON(w, http.StatusAccepted, map[string]string{
		"jobName":    jobName,
		"secretName": secretName,
		"statusUrl":  "/api/admin/restore/" + jobName,
		"hint":       "poll statusUrl until phase=Succeeded; the kuso-server rollout fires automatically on first success",
	})
}

// RestoreStatus reports Job phase and finishes a completed restore, so a
// polling client sees the rollout at once. RunRestoreFinisher does the same
// when nobody polls.
func (h *BackupHandler) RestoreStatus(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.Kube == nil {
		writeErr(w, http.StatusServiceUnavailable, "restore unavailable: no kube client")
		return
	}
	jobName := chi.URLParam(r, "jobName")
	if !strings.HasPrefix(jobName, "kuso-restore-") {
		writeErr(w, http.StatusBadRequest, "bad job name")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	job, err := h.Kube.Clientset.BatchV1().Jobs(h.Namespace).Get(ctx, jobName, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			writeErr(w, http.StatusNotFound, "job not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, "get job: "+err.Error())
		return
	}
	phase := restorePhase(job)
	resp := map[string]any{
		"jobName": jobName,
		"phase":   phase,
		"active":  job.Status.Active,
	}
	if rolled, err := h.finishRestore(ctx, job); err != nil {
		h.Logger.Error("restore: rollout", "err", err)
		resp["rolloutError"] = err.Error()
	} else if rolled {
		resp["rolloutTriggered"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

func restorePhase(job *batchv1.Job) string {
	switch {
	case job.Status.Succeeded > 0:
		return "Succeeded"
	case job.Status.Failed > 0:
		return "Failed"
	}
	return "Running"
}

const (
	restoreRolledAnnotation   = "kuso.sislelabs.com/rollout-triggered"
	restoreFinishedAnnotation = "kuso.sislelabs.com/restore-finished"
	restoreJobSelector        = "app.kubernetes.io/name=kuso-restore,app.kubernetes.io/component=job"
	restoreDataSelector       = "app.kubernetes.io/name=kuso-restore,app.kubernetes.io/component=data"
)

// finishRestore rolls kuso-server after a successful control-plane restore
// and removes the uploaded dump after any. Safe to repeat and to run on
// several replicas at once; the annotations only save later calls the work.
// rolled reports whether this call asked for the rollout.
func (h *BackupHandler) finishRestore(ctx context.Context, job *batchv1.Job) (rolled bool, err error) {
	phase := restorePhase(job)
	if phase == "Running" || job.Annotations[restoreFinishedAnnotation] == "true" {
		return false, nil
	}
	if phase == "Succeeded" && job.Annotations[restoreRolledAnnotation] != "true" {
		if err := h.triggerKusoServerRollout(ctx, job); err != nil {
			return false, err
		}
		h.annotateRestoreJob(ctx, job.Name, restoreRolledAnnotation)
		rolled = true
	}
	if key := job.Annotations[restoreKeyAnnotation]; key != "" {
		if !h.deleteStagedDump(key) {
			return rolled, nil
		}
	} else {
		name := "kuso-restore-data-" + strings.TrimPrefix(job.Name, "kuso-restore-")
		if err := h.deleteRestoreSecret(ctx, name); err != nil && !apierrors.IsNotFound(err) {
			h.Logger.Warn("restore: cleanup data secret", "secret", name, "err", err)
			return rolled, nil
		}
	}
	h.annotateRestoreJob(ctx, job.Name, restoreFinishedAnnotation)
	return rolled, nil
}

const restoreFinisherInterval = 30 * time.Second

// RunRestoreFinisher finishes completed control-plane restores until ctx
// ends, so a restore needs no client polling its status. Leader-elected.
func (h *BackupHandler) RunRestoreFinisher(ctx context.Context) {
	h.dropOrphanedRestoreData(ctx)
	t := time.NewTicker(restoreFinisherInterval)
	defer t.Stop()
	for {
		h.finishRestores(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (h *BackupHandler) finishRestores(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, restoreFinisherInterval)
	defer cancel()
	jobs, err := h.Kube.Clientset.BatchV1().Jobs(h.Namespace).List(ctx, metav1.ListOptions{LabelSelector: restoreJobSelector})
	if err != nil {
		h.Logger.Warn("restore: list jobs", "err", err)
		return
	}
	for i := range jobs.Items {
		if _, err := h.finishRestore(ctx, &jobs.Items[i]); err != nil {
			h.Logger.Error("restore: rollout", "job", jobs.Items[i].Name, "err", err)
		}
	}
}

// dropOrphanedRestoreData deletes uploaded dumps left by restores nobody
// polled before they were owned by their Job, whose Job is long gone.
func (h *BackupHandler) dropOrphanedRestoreData(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, restoreFinisherInterval)
	defer cancel()
	secs, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).List(ctx, metav1.ListOptions{LabelSelector: restoreDataSelector})
	if err != nil {
		h.Logger.Warn("restore: list data secrets", "err", err)
		return
	}
	for _, s := range secs.Items {
		stamp, ok := strings.CutPrefix(s.Name, "kuso-restore-data-")
		if !ok || len(s.OwnerReferences) > 0 || time.Since(s.CreationTimestamp.Time) < time.Hour {
			continue
		}
		if _, err := h.Kube.Clientset.BatchV1().Jobs(h.Namespace).Get(ctx, "kuso-restore-"+stamp, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
			continue
		}
		if err := h.deleteRestoreSecret(ctx, s.Name); err != nil && !apierrors.IsNotFound(err) {
			h.Logger.Warn("restore: cleanup data secret", "secret", s.Name, "err", err)
		}
	}
}

// dsnForPgTools resolves the libpq DSN from the kuso-postgres-conn
// Secret. We don't re-use KUSO_DB_DSN directly because that env var
// might be set to a host-mapped form during dev; the in-cluster
// Service hostname is what pg_dump should target.
func (h *BackupHandler) dsnForPgTools() string {
	if h.Kube == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, "kuso-postgres-conn", metav1.GetOptions{})
	if err != nil {
		return ""
	}
	if v, ok := sec.Data["dsn"]; ok && len(v) > 0 {
		return directPgDSN(string(v))
	}
	// CNPG-bootstrap shape uses 'username'; legacy / external-Postgres
	// installs may have 'user'. Try both.
	user := string(sec.Data["username"])
	if user == "" {
		user = string(sec.Data["user"])
	}
	pass := string(sec.Data["password"])
	dbName := string(sec.Data["database"])
	if dbName == "" {
		dbName = string(sec.Data["dbname"])
	}
	host := string(sec.Data["host"])
	if host == "" {
		// CNPG primary is at <cluster>-rw; that's the right
		// fallback now that the bundled Postgres is CNPG-managed.
		// Pre-v0.9.38 the StatefulSet was just kuso-postgres, but
		// upgraded clusters get the dsn key populated by the
		// dsn-stamp Job and never hit this branch.
		host = "kuso-postgres-rw"
	}
	port := string(sec.Data["port"])
	if port == "" {
		port = "5432"
	}
	if user == "" || dbName == "" {
		return ""
	}
	return directPgDSN(fmt.Sprintf("postgres://%s:%s@%s:%s/%s?sslmode=disable",
		url.QueryEscape(user), url.QueryEscape(pass), host, port, url.QueryEscape(dbName)))
}

var pgbouncerHostRe = regexp.MustCompile(`@kuso-pgbouncer((\.[A-Za-z0-9.-]+)?)(:[0-9]+)?/`)

// directPgDSN points a kuso-pgbouncer DSN at the primary, like the restore's
// direct_dsn. pg_dump's session SETs (empty search_path, statement_timeout=0)
// run as autocommit statements, so through the transaction pooler they stay
// on whichever backend ran them and leak into kuso-server's own queries.
func directPgDSN(dsn string) string {
	return pgbouncerHostRe.ReplaceAllString(dsn, "@kuso-postgres-rw${1}:5432/")
}

func (h *BackupHandler) createRestoreSecret(ctx context.Context, name string, dump []byte, job *batchv1.Job) error {
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: h.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":      "kuso-restore",
				"app.kubernetes.io/component": "data",
			},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: job.UID,
			}},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"dump.sql.gz": dump},
	}
	_, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Create(ctx, sec, metav1.CreateOptions{})
	return err
}

func (h *BackupHandler) deleteRestoreSecret(ctx context.Context, name string) error {
	return h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Delete(ctx, name, metav1.DeleteOptions{})
}

func (h *BackupHandler) createRestoreJob(ctx context.Context, jobName, secretName string) (*batchv1.Job, error) {
	zero := int32(0)
	one := int32(1)
	ttl := int32(7 * 24 * 3600) // 7d so failed jobs stick around for triage
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: h.Namespace,
			Labels: map[string]string{
				"app.kubernetes.io/name":      "kuso-restore",
				"app.kubernetes.io/component": "job",
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &zero,
			Completions:             &one,
			Parallelism:             &one,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"app.kubernetes.io/name":      "kuso-restore",
						"app.kubernetes.io/component": "psql",
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrBool(false),
					EnableServiceLinks:           ptrBool(false),
					// Pod-level security context: drop root, no
					// privilege escalation, seccomp default. The
					// pod runs psql against a Secret-backed dump —
					// nothing privileged needed. postgres:16-alpine
					// uses uid 70 (the postgres user) by default
					// when run with non-root via runAsUser; we let
					// kube pick an arbitrary high uid via
					// runAsNonRoot=true so the image's own uid 70
					// isn't a hard requirement.
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: ptrBool(true),
						RunAsUser:    ptrInt64(70),
						RunAsGroup:   ptrInt64(70),
						FSGroup:      ptrInt64(70),
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{{
						Name:            "psql",
						Image:           restoreImage,
						ImagePullPolicy: corev1.PullIfNotPresent,
						Command:         []string{"/bin/sh", "-ec"},
						Args:            []string{secretRestoreScript},
						Env: []corev1.EnvVar{{
							Name: "DSN",
							ValueFrom: &corev1.EnvVarSource{
								SecretKeyRef: &corev1.SecretKeySelector{
									LocalObjectReference: corev1.LocalObjectReference{Name: "kuso-postgres-conn"},
									Key:                  "dsn",
								},
							},
						}},
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptrBool(false),
							ReadOnlyRootFilesystem:   ptrBool(true),
							Capabilities: &corev1.Capabilities{
								Drop: []corev1.Capability{"ALL"},
							},
						},
						VolumeMounts: []corev1.VolumeMount{
							{Name: "dump", MountPath: "/data", ReadOnly: true},
							// /tmp is writable so psql can stage
							// its temp files; rootfs stays read-only.
							{Name: "tmp", MountPath: "/tmp"},
						},
					}},
					Volumes: []corev1.Volume{
						{
							Name: "dump",
							VolumeSource: corev1.VolumeSource{
								Secret: &corev1.SecretVolumeSource{
									SecretName:  secretName,
									DefaultMode: ptrInt32(0o400),
								},
							},
						},
						{
							Name: "tmp",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						},
					},
				},
			},
		},
	}
	return h.Kube.Clientset.BatchV1().Jobs(h.Namespace).Create(ctx, job, metav1.CreateOptions{})
}

// triggerKusoServerRollout is the in-cluster equivalent of
// `kubectl rollout restart deploy/kuso-server`. Kube watches the pod-
// template annotation and rolls every replica. Stamped with the Job's
// completion, so asking twice for one restore rolls once.
func (h *BackupHandler) triggerKusoServerRollout(ctx context.Context, job *batchv1.Job) error {
	at := job.CreationTimestamp.Time
	if job.Status.CompletionTime != nil {
		at = job.Status.CompletionTime.Time
	}
	patch := fmt.Sprintf(
		`{"spec":{"template":{"metadata":{"annotations":{"kuso.sislelabs.com/restartedAt":"%s"}}}}}`,
		at.UTC().Format(time.RFC3339),
	)
	_, err := h.Kube.Clientset.AppsV1().Deployments(h.Namespace).Patch(
		ctx, "kuso-server", "application/strategic-merge-patch+json",
		[]byte(patch), metav1.PatchOptions{},
	)
	return err
}

func (h *BackupHandler) annotateRestoreJob(ctx context.Context, jobName, key string) {
	patch := []byte(`{"metadata":{"annotations":{"` + key + `":"true"}}}`)
	_, err := h.Kube.Clientset.BatchV1().Jobs(h.Namespace).Patch(
		ctx, jobName, "application/strategic-merge-patch+json",
		patch, metav1.PatchOptions{},
	)
	if err != nil && h.Logger != nil {
		h.Logger.Warn("restore: annotate job", "job", jobName, "annotation", key, "err", err)
	}
}

// Tiny pointer helpers — kube types want *bool, *int32, *int64 in
// SecurityContext/SeccompProfile/etc. Inline-allocating addresses of
// literals isn't allowed; these stay alongside the only caller.
func ptrBool(b bool) *bool    { return &b }
func ptrInt32(i int32) *int32 { return &i }
func ptrInt64(i int64) *int64 { return &i }

// controlPlaneRestoreReader returns the uploaded dump as gzip. The scheduled
// control-plane backup is encrypted with kuso-controlplane-backup-key, so an
// encrypted upload is decrypted here, with the X-Kuso-Backup-Key header when
// given (a dump from another cluster, key taken from its exported bundle),
// else with this cluster's key. A non-zero status refuses the upload.
func (h *BackupHandler) controlPlaneRestoreReader(r *http.Request) (io.Reader, int, string) {
	br := bufio.NewReaderSize(r.Body, 64<<10)
	head, _ := br.Peek(8)
	if !backup.IsEncrypted(head) {
		return br, 0, ""
	}
	key := strings.TrimSpace(r.Header.Get("X-Kuso-Backup-Key"))
	if key == "" {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		k, err := kube.ControlPlaneBackupKey(ctx, h.Kube.Clientset, h.Namespace)
		if err != nil {
			return nil, http.StatusBadGateway, err.Error()
		}
		key = k
	}
	if key == "" {
		return nil, http.StatusBadRequest, "the dump is encrypted and this cluster has no " + kube.ControlPlaneBackupKeySecret + "; pass the key from the exported key bundle (CLI: --key-file)"
	}
	dr, err := backup.NewDecryptReader(br, key)
	if err != nil {
		return nil, http.StatusBadRequest, "decrypt dump: " + err.Error()
	}
	pb := bufio.NewReaderSize(dr, 64<<10)
	if magic, err := pb.Peek(2); err != nil || magic[0] != 0x1f || magic[1] != 0x8b {
		return nil, http.StatusUnprocessableEntity, fmt.Sprintf("the dump does not decrypt with key %s; it was sealed with another cluster's key: pass that key from the exported bundle (CLI: --key-file)", backup.KeyID(key))
	}
	return pb, 0, ""
}
