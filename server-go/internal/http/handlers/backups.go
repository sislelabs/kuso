package handlers

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq" // postgres driver registers itself with database/sql
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/backup"
	"kuso/server/internal/backupscope"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// BackupsHandler exposes /api/admin/backup-settings (CRUD on the
// kuso-backup-s3 Secret) and /api/projects/{p}/addons/{a}/backups
// (list + restore, gated on the same Secret existing).
type BackupsHandler struct {
	Kube  *kube.Client
	DB    *db.DB
	Audit *audit.Service
	// Addons resolves (project, addon) URL pairs to ownership-checked
	// CRs and to the project's execution namespace. Every addon-scoped
	// path here goes through it (see ownedAddon) — the raw CRName()
	// string mapping tolerates pre-qualified names, so with overlapping
	// project names ("foo" vs "foo-bar") it could resolve a sibling
	// project's addon, and the static home namespace is wrong for
	// projects with a per-project execution namespace.
	Addons    *addons.Service
	Namespace string
	Logger    *slog.Logger
	// CheckStorage is asked whether new backup settings can reach their
	// bucket before they are saved (HeadBackupBucket); nil skips the check.
	CheckStorage func(ctx context.Context, endpoint, region, accessKeyID, secretAccessKey, bucket string) error

	// testStore replaces the bucket in tests.
	testStore volumeS3
}

// ownedAddon fetches the addon CR for (project, addon), verifying it
// belongs to project, and returns it with the project's execution
// namespace (where its -conn Secret and pods live). Falls back to a
// throwaway addons.Service pinned to the home namespace when Addons
// isn't wired (tests) — ownership is still enforced.
func (h *BackupsHandler) ownedAddon(ctx context.Context, project, addon string) (*kube.KusoAddon, string, error) {
	svc := h.Addons
	if svc == nil {
		svc = addons.New(h.Kube, h.Namespace)
	}
	cr, err := svc.GetOwned(ctx, project, addon)
	if err != nil {
		return nil, "", err
	}
	return cr, svc.NamespaceFor(ctx, project), nil
}

// writeAddonErr maps an addon-resolution failure to HTTP: an unknown
// (or other-project-owned) addon is a 404, anything else a 502.
func writeAddonErr(w http.ResponseWriter, err error) {
	if errors.Is(err, addons.ErrNotFound) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if errors.Is(err, errSQLUnsupported) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeErr(w, http.StatusBadGateway, err.Error())
}

// errSQLUnsupported is an addon whose engine the SQL browser can't talk to.
var errSQLUnsupported = errors.New("the SQL browser is not supported")

const backupSecretName = "kuso-backup-s3"

func (h *BackupsHandler) Mount(r chi.Router) {
	r.Get("/api/admin/backup-settings", h.GetSettings)
	r.Put("/api/admin/backup-settings", h.PutSettings)
	r.Get("/api/admin/backup-settings/projects", h.ListScopedCredentials)
	r.Put("/api/admin/backup-settings/projects/{project}", h.PutScopedCredential)
	r.Delete("/api/admin/backup-settings/projects/{project}", h.DeleteScopedCredential)
	r.Get("/api/admin/backup-settings/projects/{project}/policy", h.ScopedCredentialPolicy)
	r.Get("/api/admin/backups/orphans", h.ListOrphanBackups)
	r.Post("/api/admin/backups/orphans/purge", h.PurgeOrphanBackups)
	r.Post("/api/admin/backups/adopt", h.AdoptBackups)
	h.mountVolumeBackups(r)
	r.Get("/api/projects/{project}/addons/{addon}/backups", h.List)
	r.Post("/api/projects/{project}/addons/{addon}/backups/restore", h.Restore)
	r.Post("/api/projects/{project}/addons/{addon}/backups/run", h.RunBackup)
	r.Post("/api/projects/{project}/addons/{addon}/backups/drill", h.Drill)
	r.Get("/api/projects/{project}/addons/{addon}/backups/drill/{job}", h.DrillStatus)
	r.Get("/api/projects/{project}/addons/{addon}/backups/jobs", h.ListJobs)
	r.Get("/api/projects/{project}/addons/{addon}/backups/jobs/{job}", h.JobStatus)
	r.Get("/api/projects/{project}/addons/{addon}/backups/object", h.DownloadObject)
	r.Get("/api/projects/{project}/addons/{addon}/pitr", h.GetPITR)
	r.Put("/api/projects/{project}/addons/{addon}/pitr", h.SetPITR)
	r.Post("/api/projects/{project}/addons/{addon}/pitr/restore", h.RestorePITR)
	r.Delete("/api/projects/{project}/addons/{addon}/pitr/archive", h.PurgePITR)
	// Direct on-demand dump, streamed to the caller. Independent of the
	// kuso-backup-s3 config, so it works when List/Restore return 503.
	r.Get("/api/projects/{project}/addons/{addon}/backups/download", h.Download)
	// SQL browser: list tables + run a read-only SELECT against the
	// addon's postgres. The query is wrapped in a read-only
	// transaction with a statement_timeout — defence in depth against
	// a stray `; DROP TABLE` or a runaway scan.
	r.Get("/api/projects/{project}/addons/{addon}/sql/databases", h.SQLDatabases)
	r.Get("/api/projects/{project}/addons/{addon}/sql/tables", h.SQLTables)
	r.Post("/api/projects/{project}/addons/{addon}/sql/query", h.SQLQuery)
	// Structured data browser/editor (sql_data.go): per-table schema +
	// paginated rows + PK-targeted insert/update/delete. The raw /sql/query
	// runner above stays read-only; ALL writes flow through these.
	r.Get("/api/projects/{project}/addons/{addon}/sql/columns", h.SQLColumns)
	r.Get("/api/projects/{project}/addons/{addon}/sql/rows", h.SQLRows)
	r.Post("/api/projects/{project}/addons/{addon}/sql/rows", h.SQLInsertRow)
	r.Patch("/api/projects/{project}/addons/{addon}/sql/rows", h.SQLUpdateRow)
	r.Delete("/api/projects/{project}/addons/{addon}/sql/rows", h.SQLDeleteRow)
}

// BackupSettings is the wire shape. We never echo the secret access
// key on GET — clients see whether it's set, not the value itself.
type BackupSettings struct {
	Bucket          string `json:"bucket"`
	Endpoint        string `json:"endpoint"`
	Region          string `json:"region"`
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey,omitempty"`
	HasSecret       bool   `json:"hasSecret"`
	// AllowInsecureHTTP must be set to save an http:// endpoint (BLOB-7).
	AllowInsecureHTTP bool `json:"allowInsecureHttp,omitempty"`
}

func (h *BackupsHandler) GetSettings(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		writeJSON(w, http.StatusOK, BackupSettings{})
		return
	}
	if err != nil {
		h.Logger.Error("backup: get secret", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	out := BackupSettings{
		Bucket:      string(sec.Data["bucket"]),
		Endpoint:    string(sec.Data["endpoint"]),
		Region:      string(sec.Data["region"]),
		AccessKeyID: string(sec.Data["accessKeyId"]),
		HasSecret:   len(sec.Data["secretAccessKey"]) > 0,

		AllowInsecureHTTP: string(sec.Data[backupInsecureHTTPKey]) == "true",
	}
	writeJSON(w, http.StatusOK, out)
}

var backupBucketRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// validateBackupBucket applies the S3 bucket naming rules. A CLI once saved
// "--help" as the bucket, and every backup Job failed against it.
func validateBackupBucket(b string) error {
	switch {
	case !backupBucketRe.MatchString(b):
		return fmt.Errorf("%q is not an S3 bucket name: 3-63 lowercase letters, digits, dots or hyphens, starting and ending with a letter or digit", b)
	case strings.Contains(b, ".."):
		return fmt.Errorf("%q is not an S3 bucket name: no two dots in a row", b)
	case net.ParseIP(b) != nil:
		return fmt.Errorf("%q is not an S3 bucket name: it is an IP address", b)
	case strings.HasPrefix(b, "xn--") || strings.HasSuffix(b, "-s3alias") || strings.HasSuffix(b, "--ol-s3"):
		return fmt.Errorf("%q is not an S3 bucket name: the xn-- prefix and -s3alias / --ol-s3 suffixes are reserved", b)
	}
	return nil
}

func (h *BackupsHandler) PutSettings(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var req BackupSettings
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Bucket == "" || req.Endpoint == "" || req.AccessKeyID == "" {
		writeErr(w, http.StatusBadRequest, "bucket, endpoint, accessKeyId required")
		return
	}
	if err := validateBackupBucket(req.Bucket); err != nil {
		writeErr(w, http.StatusBadRequest, "bucket: "+err.Error())
		return
	}
	// Endpoint goes verbatim into the backup Job's S3 client. Same
	// SSRF surface as the notification webhook URL — IMDS, RFC1918,
	// .svc DNS would all succeed against an admin-set endpoint.
	if err := validateWebhookURL(req.Endpoint); err != nil {
		writeErr(w, http.StatusBadRequest, "endpoint: "+err.Error())
		return
	}
	insecure, err := checkBackupEndpointScheme(req.Endpoint, req.AllowInsecureHTTP)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "endpoint: "+err.Error())
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()

	// Read the existing Secret so we can preserve secretAccessKey
	// when the client didn't send a new one (PUT-with-unchanged
	// semantic — empty field means "don't touch").
	var existing *corev1.Secret
	if got, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{}); err == nil {
		existing = got
	}
	data := map[string][]byte{
		"bucket":      []byte(req.Bucket),
		"endpoint":    []byte(req.Endpoint),
		"region":      []byte(req.Region),
		"accessKeyId": []byte(req.AccessKeyID),
	}
	if insecure {
		data[backupInsecureHTTPKey] = []byte("true")
	}
	if req.SecretAccessKey != "" {
		data["secretAccessKey"] = []byte(req.SecretAccessKey)
	} else if existing != nil {
		data["secretAccessKey"] = existing.Data["secretAccessKey"]
	}
	if len(data["secretAccessKey"]) == 0 {
		writeErr(w, http.StatusBadRequest, "secretAccessKey required on first save")
		return
	}
	// A wrong key used to be saved, fanned out to every project, and found
	// only when the next nightly backup failed.
	if h.CheckStorage != nil {
		if err := h.CheckStorage(ctx, req.Endpoint, req.Region, req.AccessKeyID, string(data["secretAccessKey"]), req.Bucket); err != nil {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("these settings cannot reach bucket %q, so nothing was saved: %v", req.Bucket, err))
			return
		}
	}

	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      backupSecretName,
			Namespace: h.Namespace,
			Labels:    map[string]string{"app.kubernetes.io/managed-by": "kuso-server"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	if existing == nil {
		_, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Create(ctx, sec, metav1.CreateOptions{})
		if err != nil {
			h.Logger.Error("backup: create secret", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
	} else {
		sec.ResourceVersion = existing.ResourceVersion
		_, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Update(ctx, sec, metav1.UpdateOptions{})
		if err != nil {
			h.Logger.Error("backup: update secret", "err", err)
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
	}
	// Custom-namespace projects back up with their own copy of this
	// Secret; without a re-sync a rotated key only reached them on the
	// next server restart. The settings are saved either way, and the
	// boot sweep retries, so a failed copy is logged rather than failing
	// the request.
	if n, err := h.Kube.HealBackupSecrets(ctx); err != nil {
		h.Logger.Warn("backup: sync secret copies", "synced", n, "err", err)
	}
	keyNote := ""
	if req.SecretAccessKey != "" {
		keyNote = ", secret key changed"
	}
	if insecure {
		keyNote += ", plain http allowed"
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     auditUser(ctx),
		Severity: "critical",
		Action:   "backup.settings",
		Resource: backupSecretName,
		Message:  "backup storage set to " + req.Endpoint + "/" + req.Bucket + keyNote,
	})
	w.WriteHeader(http.StatusNoContent)
}

// BackupObject is one item in the list — the S3 key, size, and the
// timestamp parsed out of the key suffix (we name dumps with a
// strict format so this is reliable).
type BackupObject struct {
	Key  string    `json:"key"`
	Size int64     `json:"size"`
	When time.Time `json:"when"`
	// Kind is "pre-restore" for the copy a restore took of the data it was
	// about to overwrite, with the backup that restore loaded and who ran
	// it; empty for a scheduled or manual run.
	Kind        string `json:"kind,omitempty"`
	RestoredKey string `json:"restoredKey,omitempty"`
	RestoredBy  string `json:"restoredBy,omitempty"`
}

// isManifestKey reports whether an S3 key is a sidecar (a manifest, or the
// users of a mongodb dump) rather than a restorable artifact.
func isManifestKey(key string) bool {
	return strings.HasSuffix(key, ".manifest.json") || strings.HasSuffix(key, ".users.archive.gz")
}

// backupListLimit caps the List response. An s3 addon's prefix holds one
// object per file per snapshot, so it can run to many thousands of keys.
const backupListLimit = 200

// listNewestBackups pages through every key under prefix and returns the
// newest limit restorable backups (newest first) plus the total count.
// Keys start with a YYYYMMDDTHHMMSSZ stamp, so descending key order is
// newest first; S3 itself returns keys ascending, 1000 per page.
func listNewestBackups(ctx context.Context, cli s3.ListObjectsV2APIClient, bucket, prefix string, limit int) ([]BackupObject, int, error) {
	return listOwnedBackups(ctx, cli, bucket, prefix, limit, nil)
}

// listOwnedBackups is listNewestBackups restricted to the objects keep
// accepts (nil keeps all).
func listOwnedBackups(ctx context.Context, cli s3.ListObjectsV2APIClient, bucket, prefix string, limit int, keep func(BackupObject) bool) ([]BackupObject, int, error) {
	var items []BackupObject
	p := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, 0, err
		}
		for _, o := range page.Contents {
			key := aws.ToString(o.Key)
			if isManifestKey(key) || isOwnerMarkerKey(key) || pitr.IsArchiveKey(prefix, key) {
				continue // sidecar or WAL archive, not a restorable dump
			}
			when := time.Time{}
			if o.LastModified != nil {
				when = *o.LastModified
			}
			obj := BackupObject{Key: key, Size: aws.ToInt64(o.Size), When: when}
			if keep != nil && !keep(obj) {
				continue
			}
			items = append(items, obj)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Key > items[j].Key })
	total := len(items)
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []BackupObject{}
	}
	return items, total, nil
}

const s3SnapshotManifest = ".kuso-snapshot.manifest.json"

type s3SnapshotLister interface {
	s3.ListObjectsV2APIClient
	s3ObjectHeader
}

// listS3Snapshots lists an s3 addon's snapshots: one row per .snap-<stamp>/ or
// .snap-<stamp>.bucket-<name>/ prefix (without ".snap-" a full copy from
// before they shared objects), keyed by that prefix (restore accepts
// it), newest first, plus the total. Listing objects instead filled the
// capped response with the newest snapshot's files (BLOB-3). A prefix
// without its manifest is a run that failed partway (every completed run
// writes one, encrypted or not) and is left out (BLOB-8).
func listS3Snapshots(ctx context.Context, cli s3SnapshotLister, bucket, prefix string, limit int, keep func(BackupObject) bool) ([]BackupObject, int, error) {
	var items []BackupObject
	p := s3.NewListObjectsV2Paginator(cli, &s3.ListObjectsV2Input{
		Bucket:    aws.String(bucket),
		Prefix:    aws.String(prefix),
		Delimiter: aws.String("/"),
	})
	for p.HasMorePages() {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, 0, err
		}
		for _, cp := range page.CommonPrefixes {
			snap := aws.ToString(cp.Prefix)
			when := backupObjectTime(prefix, snap, time.Time{})
			if when.IsZero() {
				continue // not a snapshot
			}
			obj := BackupObject{Key: snap, When: when}
			if keep != nil && !keep(obj) {
				continue
			}
			if _, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(snap + s3SnapshotManifest)}); err != nil {
				if isS3NotFound(err) {
					continue
				}
				return nil, 0, err
			}
			items = append(items, obj)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].When.Equal(items[j].When) {
			return items[i].When.After(items[j].When)
		}
		return items[i].Key > items[j].Key
	})
	total := len(items)
	if len(items) > limit {
		items = items[:limit]
	}
	if items == nil {
		items = []BackupObject{}
	}
	return items, total, nil
}

// instanceTenantBackupLoc is where an instance-shared tenant's database is
// backed up: the instance addon's CronJob dumps every database on the shared
// server as <prefix><ts>.db-<db>.sql.gz.
type instanceTenantBackupLoc struct {
	bucket string // the instance addon's bucket override, "" = instance-wide
	prefix string
	db     string
	// owner decides which of db's dumps are this tenant's: one older than
	// its CR may be a predecessor's whose database mapped to the same name
	// (BLOB-3).
	owner kube.BackupOwner
	// The instance addon's backup key Secret (home namespace).
	keyNS, keyName string
}

// markerPrefix holds the tenant's owner marker. A prefix of its own, so the
// instance addon's marker and the retention prune never meet it.
func (l *instanceTenantBackupLoc) markerPrefix() string {
	return l.prefix + ".tenants/" + l.db + "/"
}

// owns reports whether key is one of this tenant's per-database dumps,
// whichever addon of that name took it.
func (l *instanceTenantBackupLoc) owns(key string) bool {
	rest, ok := strings.CutPrefix(key, l.prefix)
	if !ok || strings.Contains(rest, "/") {
		return false
	}
	m := siblingDumpRe.FindStringSubmatch(rest)
	return m != nil && m[1] == l.db
}

// instanceTenantBackups resolves an instance-shared tenant's backup location.
// nil, nil = the instance server has no kuso backing addon (external server),
// so nothing is backed up. The tenant database comes from the tenant's own
// conn Secret, so a tenant can only ever see its own dumps.
func (h *BackupsHandler) instanceTenantBackups(ctx context.Context, ns string, cr *kube.KusoAddon) (*instanceTenantBackupLoc, error) {
	backing, err := h.Kube.GetKusoAddon(ctx, h.Namespace, "kuso-instance-"+cr.Spec.UseInstanceAddon)
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get instance addon: %w", err)
	}
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, addons.ConnSecretName(cr.Name), metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("read tenant conn secret: %w", err)
	}
	dbName := string(sec.Data["POSTGRES_DB"])
	if !validDBName.MatchString(dbName) {
		return nil, fmt.Errorf("tenant conn secret has no valid POSTGRES_DB")
	}
	proj := backing.Spec.Project
	if proj == "" {
		proj = backing.Labels[kube.LabelProject]
	}
	return &instanceTenantBackupLoc{
		bucket: backing.BackupBucket(""), prefix: proj + "/" + backing.Name + "/", db: dbName,
		owner: kube.BackupOwnerOf(cr),
		keyNS: h.Namespace, keyName: backup.KeySecretName(backing.Name),
	}, nil
}

func (h *BackupsHandler) List(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	ctx, cancel := backupCtx(r)
	defer cancel()
	// Listing an addon's backups returns only S3 object metadata (keys,
	// sizes, timestamps) — not the data itself — so editor is enough.
	// The data-revealing surfaces (SQL browser, secret values) are
	// separately admin-gated in role-system v2.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}

	// Ownership: resolve through ownedAddon (GetOwned) rather than a raw
	// CRName() — CRName tolerates pre-qualified input, so a same-project
	// short/FQN alias could otherwise list a sibling addon's backup keys.
	// The FQN below is derived from the verified CR's name, never the raw
	// caller input. Data-revealing paths (Download/Restore/SQL) already do
	// this; List must too so the file's invariant holds on every path.
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}

	cli, bucket, err := h.s3Client(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	// An instance-shared tenant has no dumps of its own: its database is
	// dumped by the instance addon, under that addon's prefix.
	if cr.Spec.UseInstanceAddon != "" {
		loc, err := h.instanceTenantBackups(ctx, ns, cr)
		if err != nil {
			h.Logger.Error("backup: resolve instance tenant backups", "err", err)
			writeErr(w, http.StatusBadGateway, "list failed: "+err.Error())
			return
		}
		items := []BackupObject{}
		total := 0
		if loc != nil {
			if loc.bucket != "" {
				bucket = loc.bucket
			}
			all, _, err := listNewestBackups(ctx, cli, bucket, loc.prefix, math.MaxInt)
			if err != nil {
				h.Logger.Error("backup: list", "err", err)
				writeErr(w, http.StatusBadGateway, "list failed: "+err.Error())
				return
			}
			own := h.tenantOwnership(ctx, cli, bucket, loc)
			for _, it := range all {
				if loc.owns(it.Key) && own.owns(backupObjectTime(loc.prefix, it.Key, it.When)) {
					items = append(items, it)
				}
			}
			total = len(items)
			if len(items) > backupListLimit {
				items = items[:backupListLimit]
			}
		}
		w.Header().Set("X-Total-Count", strconv.Itoa(total))
		writeJSON(w, http.StatusOK, items)
		return
	}
	// Honour a per-addon bucket override — the CronJob writes there, so
	// listing the instance bucket would report "no backups" for an addon
	// that is being backed up correctly.
	bucket = cr.BackupBucket(bucket)
	// CronJob uploads to s3://bucket/<project>/<addon-fqn>/<ts>.sql.gz
	// where <addon-fqn> = the helm release name = the CR's metadata.name.
	addonFQN := cr.Name
	prefix := project + "/" + addonFQN + "/"
	own := h.addonBackupOwnership(ctx, cli, bucket, prefix, cr)
	keep := func(o BackupObject) bool { return own.owns(backupObjectTime(prefix, o.Key, o.When)) }
	var items []BackupObject
	var total int
	if cr.Spec.Kind == "s3" {
		items, total, err = listS3Snapshots(ctx, cli, bucket, prefix, backupListLimit, keep)
	} else {
		items, total, err = listOwnedBackups(ctx, cli, bucket, prefix, backupListLimit, keep)
	}
	if err != nil {
		h.Logger.Error("backup: list", "err", err)
		writeErr(w, http.StatusBadGateway, "list failed: "+err.Error())
		return
	}
	h.markPreRestoreDumps(ctx, project, cr.Name, items)
	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	writeJSON(w, http.StatusOK, items)
}

// RestoreRequest names which backup to restore. We accept the full
// S3 key so the client doesn't have to reconstruct the prefix.
type RestoreRequest struct {
	Key string `json:"key"`
	// Into is the destination addon. Empty = restore in-place
	// (overwrites the source addon's data — destructive). Non-empty
	// = restore into the addon with this name; the addon must
	// already exist (create it via the normal addon flow first
	// with the same kind).
	Into string `json:"into,omitempty"`
	// Confirm must echo the destination addon name for an IN-PLACE
	// restore — i.e. whenever the destination CR resolves to the SAME CR
	// as the source (Into == "", Into == source, or Into a different
	// alias of the same addon such as the short vs fully-qualified name).
	// The restore streams the dump into the target's own database via
	// `psql --single-transaction`, overwriting live data — the same blast
	// radius as an addon Delete, which is why it demands the same typed
	// acknowledgement. Ignored only when restoring into a GENUINELY
	// distinct sibling addon (non-destructive to the source).
	Confirm string `json:"confirm,omitempty"`
	// AllowUnverified restores a backup that has no checksum manifest
	// (taken before manifests existed). Without it the Job refuses one.
	AllowUnverified bool `json:"allowUnverified,omitempty"`
	// SkipSnapshot skips the automatic backup of the destination taken
	// before the restore overwrites it.
	SkipSnapshot bool `json:"skipSnapshot,omitempty"`
	// Replace (postgres) empties the destination database in the restore's
	// transaction first, so objects newer than the backup neither block it
	// nor survive it.
	Replace bool `json:"replace,omitempty"`
}

// Restore creates a one-shot Job that downloads the backup and pipes
// it into psql. The Job inherits the cluster-wide kuso-backup-s3
// Secret + the per-addon -conn Secret for DB credentials. Returns
// the Job name so the client can tail logs.
func (h *BackupsHandler) Restore(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	var req RestoreRequest
	if err := decodeStrict(r.Body, &req); err != nil || req.Key == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "key required"))
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	// Editor — Restore overwrites the live DB with a snapshot
	// (destructive write). It does not return data to the caller, and
	// mayRestoreInto keeps it from where the caller could read it, so it's
	// a write-grade action, not a secret-read one; editor (the v2 write
	// role) is the right bar. The data-READING surfaces (SQL browser,
	// secret values, export) are separately admin-gated.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	// Cross-tenant key guard: req.Key arrives from the client and is
	// splatted into the restore Job's KEY env var. List scopes by
	// prefix (project + "/" + addonFQN + "/"); Restore must enforce
	// the same — restoring across addons within the same project is
	// fine (for an admin, mayRestoreInto), across projects is not. The explicit empty-project check
	// keeps the gate sound if a future refactor makes the URL param
	// optional (HasPrefix("foo", "/") is true for any leading slash).
	// An instance-shared tenant's dumps live under the instance addon's
	// prefix; those keys are verified against the tenant's own database
	// once the source addon is resolved below.
	maybeInstanceKey := strings.HasPrefix(req.Key, "kuso-instance/")
	if project == "" || (!strings.HasPrefix(req.Key, project+"/") && !maybeInstanceKey) {
		writeErr(w, http.StatusBadRequest, "key must live under this project's prefix")
		return
	}
	// `..` traversal escapes the project prefix. The S3 SDK doesn't
	// decode percent-encoding and neither does `aws s3 cp` in the
	// Job, so a literal `..` is the only shape we need to reject.
	if strings.Contains(req.Key, "..") || strings.ContainsRune(req.Key, '\x00') {
		writeErr(w, http.StatusBadRequest, "invalid key")
		return
	}

	// Destination addon — defaults to the source (in-place /
	// destructive). When `into` is set, we restore into a sibling
	// addon, leaving the source untouched. The new addon must
	// already exist; we don't create it here so the flow stays
	// auditable (you saw the addon before you ran restore).
	destAddon := addon
	if req.Into != "" {
		destAddon = req.Into
	}
	// Resolve BOTH addons through the ownership-checked path. This (a)
	// yields the project's execution namespace — the -conn Secret the
	// restore Job references and the Job itself must live there, not in
	// the static home namespace — and (b) blocks a cross-project write:
	// `into` accepts pre-qualified names, so without the ownership check
	// a foo-authorized caller passing into="foo-bar-pg" would restore
	// INTO the sibling project foo-bar's database.
	srcCR, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	var tenantLoc *instanceTenantBackupLoc
	if !strings.HasPrefix(req.Key, project+"/") {
		// Only the source tenant's own per-database dump is accepted from
		// outside the project prefix.
		if srcCR.Spec.UseInstanceAddon != "" {
			if tenantLoc, err = h.instanceTenantBackups(ctx, ns, srcCR); err != nil {
				h.Logger.Error("backup: resolve instance tenant backups", "err", err)
				writeErr(w, http.StatusBadGateway, "resolve instance backups: "+err.Error())
				return
			}
		}
		if tenantLoc == nil || !tenantLoc.owns(req.Key) {
			writeErr(w, http.StatusBadRequest, "key must live under this project's prefix")
			return
		}
	}
	destCR := srcCR
	if req.Into != "" {
		if destCR, _, err = h.ownedAddon(ctx, project, destAddon); err != nil {
			writeAddonErr(w, err)
			return
		}
		if claims, _ := auth.ClaimsFromContext(ctx); destCR.Name != srcCR.Name && claims.ProductionGated(project) {
			refuseProduction(ctx, w, project)
			return
		}
		// Kind compatibility — refuse to point a postgres dump at a
		// redis addon (the seed Job would only fail mid-restore with
		// an opaque psql error after the dump's already partially
		// streamed).
		if srcCR.Spec.Kind != "" && destCR.Spec.Kind != "" &&
			srcCR.Spec.Kind != destCR.Spec.Kind {
			writeErr(w,

				http.StatusBadRequest, fmt.Sprintf("kind mismatch: source addon %q is %s, destination %q is %s",
					addon, srcCR.Spec.Kind, destAddon, destCR.Spec.Kind))

			return
		}
	}
	if !mayRestoreInto(destCR, tenantLoc != nil && destCR.Name == srcCR.Name || strings.HasPrefix(req.Key, project+"/"+destCR.Name+"/")) && !callerCanReadSecrets(ctx, h.DB, project) {
		writeErr(w, http.StatusForbidden, fmt.Sprintf(
			"forbidden: restoring this backup into %q requires the project admin role; an editor may restore an addon's own backups into that addon", destAddon))
		return
	}
	// The key must belong to a LIVE addon of this project, and be one of
	// its own dumps rather than a deleted same-name predecessor's (BLOB-3).
	if code, msg := h.restoreKeyOwned(ctx, project, req.Key, tenantLoc); code != 0 {
		writeErr(w, code, msg)
		return
	}
	// Typed-confirmation guard. Every restore is destructive to its
	// destination: the dumps are pg_dump --clean, so the target's tables are
	// dropped and recreated whether it is the source addon (in place) or a
	// sibling via `into`. The caller must echo the destination addon name in
	// `confirm`, mirroring AddonsHandler.Delete's ?confirm=<addon> gate.
	if restoreNeedsConfirm(destAddon, req.Confirm) {
		writeErr(w,
			http.StatusBadRequest, fmt.Sprintf("restore overwrites %q's live data — set \"confirm\":%q to acknowledge", destAddon, destAddon))
		return
	}
	// Resolve the restore shell by the destination addon's kind before any
	// side effect: an unrestorable kind is a 400, not a mirrored Secret plus
	// a doomed Job. (src/dest kinds are already
	// validated equal above when restoring into a sibling.)
	restoreShell, err := restoreScriptForKind(destCR.Spec.Kind)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if backup.EngineConnKeys(destCR.Spec.Kind) != nil && isExternalAddon(destCR) {
		writeErr(w, http.StatusBadRequest, "restoring into an external "+destCR.Spec.Kind+" is not supported; restore into a kuso addon")
		return
	}
	loaderImage := ""
	if isRedisKind(destCR.Spec.Kind) {
		if isExternalAddon(destCR) {
			writeErr(w, http.StatusBadRequest, "restoring into an external "+destCR.Spec.Kind+" is not supported; restore into a kuso addon")
			return
		}
		if loaderImage, err = h.redisLoaderImage(ctx, ns, destCR); err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
	}
	if req.Replace && destCR.Spec.Kind != "postgres" {
		writeErr(w, http.StatusBadRequest, "replace is for postgres addons only")
		return
	}
	// The restore Job's env sources BUCKET/S3_ENDPOINT/AWS creds from the
	// kuso-backup-s3 Secret, which SetSettings only ever writes into the
	// HOME namespace. For a project with a per-project execution namespace,
	// a Job in `ns` referencing that secret would fail
	// CreateContainerConfigError ("secret kuso-backup-s3 not found") and,
	// with BackoffLimit=0, never run — while the API still returned 200 +
	// jobName. Mirror the secret into `ns` first (or fail with a clear
	// "backups not configured" error if it doesn't exist in home) so the
	// Job can actually start. The scheduled-backup CronJob path is
	// chart-rendered into the project ns with its own secret, so it's
	// unaffected by this gap.
	//
	// A project with its own (scoped) key restores through it and gets no
	// copy of the bucket-wide key (BLOB-R1).
	release, ok := h.beginAddonOp(ctx, w, ns, destCR.Name, addonop.Restore)
	if !ok {
		return
	}
	defer release()
	releaseName := destCR.Name
	jobName := addonop.JobName(releaseName, "restore", time.Now())
	credSecret, credCopy, err := h.restoreCredentialSecret(ctx, ns, project, jobName, tenantLoc != nil)
	if err != nil {
		if errors.Is(err, addons.ErrNotFound) {
			writeErr(w, http.StatusPreconditionFailed, "backups not configured: kuso-backup-s3 secret missing (set backup settings first)")
			return
		}
		h.Logger.Error("backup: resolve restore s3 credential", "err", err, "ns", ns)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// Bucket from the SOURCE addon — the artifact being restored lives
	// where its own CronJob wrote it, which may not be the destination's
	// bucket when restoring into a sibling.
	srcBucket := srcCR.BackupBucket("")
	if tenantLoc != nil {
		srcBucket = tenantLoc.bucket
	}
	restoreEnv := append(restoreConnEnv(destCR.Spec.Kind, releaseName, isExternalAddon(destCR)), restoreS3EnvFrom(credSecret, srcBucket)...)
	if destCR.Spec.Kind == "postgres" {
		restoreEnv = append(restoreEnv, corev1.EnvVar{Name: "PGOPTIONS", Value: "-c lock_timeout=" + restoreLockTimeout})
	}
	restoreEnv = append(append(restoreEnv, mysqlAdminEnv(destCR)...), postgresAdminEnv(destCR)...)
	// A multi-DB addon's sibling dump (`<ts>.db-<name>.sql.gz`) is a
	// `--clean` dump of THAT logical database. Fed to the conn Secret's
	// POSTGRES_DB it would drop and replace the primary DB's tables.
	siblingDB, err := siblingDumpDB(destCR.Spec.Kind, req.Key)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// An instance tenant's dump IS its database: restore it into the
	// destination's own POSTGRES_DB as the tenant role, never by name onto
	// another database of the shared server.
	if tenantLoc != nil {
		siblingDB = ""
	}
	if siblingDB != "" && isExternalAddon(destCR) {
		// The external restore goes through the conn's DSN, which names the
		// primary database; a per-database dump would overwrite it.
		writeErr(w, http.StatusBadRequest, "per-database dumps cannot be restored into an external addon")
		return
	}
	if siblingDB != "" {
		if destCR.Spec.Kind == "mysql" {
			restoreEnv = overrideEnv(restoreEnv, literalEnv("MYSQL_DB", siblingDB))
			restoreEnv = append(restoreEnv, corev1.EnvVar{Name: "RESTORE_CREATE_DB", Value: "1"})
		} else {
			restoreEnv = overrideEnv(restoreEnv, literalEnv("POSTGRES_DB", siblingDB))
			restoreEnv = append(restoreEnv, envFromSecret("RESTORE_ADMIN_DB", releaseName+"-conn", "POSTGRES_DB"))
		}
	}
	if req.AllowUnverified {
		restoreEnv = append(restoreEnv, corev1.EnvVar{Name: "ALLOW_UNVERIFIED", Value: "1"})
	}
	if req.Replace {
		restoreEnv = append(restoreEnv, corev1.EnvVar{Name: "RESTORE_REPLACE", Value: "1"})
	}
	if destCR.Name != srcCR.Name {
		restoreEnv = append(restoreEnv, corev1.EnvVar{Name: "RESTORE_STRIP_OWNERSHIP", Value: "1"})
	}

	keyEnv, keyCopy, err := h.restoreKeyEnv(ctx, ns, jobName, project, req.Key, tenantLoc)
	if err != nil {
		h.Logger.Error("backup: resolve backup encryption key", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	restoreEnv = append(restoreEnv, keyEnv)

	job := buildRestoreJob(ns, jobName, project, destAddon, addon, restoreShell,
		append([]corev1.EnvVar{literalEnv("KEY", req.Key)}, restoreEnv...))
	job.Labels[labelRestoreDest] = destCR.Name
	if destCR.Labels[kube.LabelRestoreTest] != "" {
		// A scheduled test of the source's backup: a drill to whoever watches.
		job.Labels["kuso.sislelabs.com/role"] = drillRole
		job.Labels["kuso.sislelabs.com/addon"] = srcCR.Name
		job.Annotations = map[string]string{"kuso.sislelabs.com/drill-key": req.Key}
	}
	if loaderImage != "" {
		addRedisLoader(job, loaderImage)
	}

	resp := map[string]string{}
	var preSnap *db.PreRestoreSnapshot
	if !req.SkipSnapshot {
		snap, since, warning, err := h.startPreRestoreSnapshot(ctx, ns, destCR)
		if err != nil {
			h.Logger.Error("backup: pre-restore snapshot", "err", err)
			writeErr(w, http.StatusBadGateway, err.Error()+" (retry with skipSnapshot to restore without one)")
			return
		}
		if warning != "" {
			resp["warning"] = warning
		}
		if snap != nil {
			resp["snapshotJob"] = snap.Name
			preSnap = &db.PreRestoreSnapshot{Project: project, Addon: destCR.Name, Since: since, Job: snap.Name, RestoredKey: req.Key, RestoredBy: auditUsername(ctx)}
			job.Spec.Template.Spec.InitContainers = append([]corev1.Container{
				snapshotWaitContainer(credSecret, destCR.BackupBucket(""), project+"/"+destCR.Name+"/", since,
					snapshotSeries(req.Key, siblingDB), siblingDB,
					append(restoreConnEnv(destCR.Spec.Kind, destCR.Name, false), mysqlAdminEnv(destCR)...))}, job.Spec.Template.Spec.InitContainers...)
			deadline := *job.Spec.ActiveDeadlineSeconds + int64(snapshotWait.Seconds())
			job.Spec.ActiveDeadlineSeconds = &deadline
		}
	}
	created, err := h.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		h.Logger.Error("backup: create restore job", "err", err)
		if credCopy {
			_ = h.Kube.Clientset.CoreV1().Secrets(ns).Delete(ctx, credSecret, metav1.DeleteOptions{})
		}
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	if keyCopy != "" {
		if err := h.createRestoreKeyCopy(ctx, created, project, keyCopy); err != nil {
			h.Logger.Error("backup: copy backup key for restore", "err", err)
			bg := metav1.DeletePropagationBackground
			_ = h.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, created.Name, metav1.DeleteOptions{PropagationPolicy: &bg})
			writeErr(w, http.StatusInternalServerError, "internal")
			return
		}
	}
	if credCopy {
		h.adoptJobSecret(ctx, ns, created, credSecret)
	}
	if preSnap != nil && h.DB != nil {
		if err := h.DB.RecordPreRestoreSnapshot(ctx, *preSnap); err != nil {
			h.Logger.Warn("backup: record pre-restore snapshot; the list will show it as a scheduled dump", "job", preSnap.Job, "err", err)
		}
	}
	// Audit: destructive cross-DB write. Logged regardless of
	// outcome so a half-completed restore (Job created but pod
	// crashed) still leaves a trail.
	if h.Audit != nil {
		uid := ""
		if c, ok := auth.ClaimsFromContext(ctx); ok && c != nil {
			uid = c.UserID
		}
		h.Audit.Log(ctx, audit.Entry{
			User:     uid,
			Severity: "warn",
			Action:   "addon.restore",
			Pipeline: project,
			App:      destAddon,
			Resource: "kusoaddon",
			Message:  fmt.Sprintf("restore from key=%s into project=%s addon=%s job=%s replace=%t", req.Key, project, destAddon, created.Name, req.Replace),
		})
	}
	resp["job"] = created.Name
	writeJSON(w, http.StatusCreated, resp)
}

// siblingDumpRe matches the per-logical-DB dump the postgres and mysql backup
// CronJobs write next to the primary one: <project>/<addon>/<ts>.db-<name>.sql.gz.
var siblingDumpRe = regexp.MustCompile(`^\d{8}T\d{6}Z\.db-(.*)\.sql\.gz$`)

// siblingKeyRe finds the same in a full key. The name may hold a "/" when the
// dump is from before the CronJobs escaped it.
var siblingKeyRe = regexp.MustCompile(`(?s)/\d{8}T\d{6}Z\.db-(.*)\.sql\.gz$`)

// The characters db_key in the chart's _backup-prune.tpl escapes in a
// database's part of its backup key.
var (
	dbKeyEscape   = strings.NewReplacer("%", "%25", "/", "%2F", "|", "%7C", `"`, "%22", `\`, "%5C")
	dbKeyUnescape = strings.NewReplacer("%25", "%", "%2F", "/", "%7C", "|", "%22", `"`, "%5C", `\`)
)

// dumpedDBName reports whether a backup of a database with this name can be
// restored. The scripts pass the name as data, so only what a server or a
// line-based listing can't hold is out, and for mysql what would need
// escaping inside its backquoted statements.
func dumpedDBName(kind, name string) bool {
	if name == "" || len(name) > 255 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return false
	}
	return kind != "mysql" || !strings.ContainsAny(name, "`\\")
}

// literalEnv is an env var kubelet doesn't expand "$(VAR)" in.
func literalEnv(name, value string) corev1.EnvVar {
	return corev1.EnvVar{Name: name, Value: strings.ReplaceAll(value, "$", "$$")}
}

// siblingDumpDB returns the logical database a sibling dump key belongs to,
// "" for a primary dump, or an error when the key claims to be a sibling
// dump but the name can't be a database (restoring it into the
// primary DB instead would overwrite the wrong data).
func siblingDumpDB(kind, key string) (string, error) {
	m := siblingKeyRe.FindStringSubmatch(key)
	if m == nil {
		return "", nil
	}
	if kind != "" && kind != "postgres" && kind != "mysql" {
		return "", fmt.Errorf("per-database dump %q can only be restored into a postgres or mysql addon", key)
	}
	name := dbKeyUnescape.Replace(m[1])
	if !dumpedDBName(kind, name) {
		return "", fmt.Errorf("per-database dump %q names an invalid database %q", key, name)
	}
	return name, nil
}

// overrideEnv replaces the env var with the same name (or appends it).
func overrideEnv(env []corev1.EnvVar, v corev1.EnvVar) []corev1.EnvVar {
	for i := range env {
		if env[i].Name == v.Name {
			env[i] = v
			return env
		}
	}
	return append(env, v)
}

// restoreNeedsConfirm reports whether the typed confirmation is missing.
// destAddon is the name the caller addressed (the URL addon, or `into`), so
// short-name/FQN aliasing of the same CR still has to echo that exact name.
func restoreNeedsConfirm(destAddon, confirm string) bool {
	return confirm != destAddon
}

// restoreScriptForKind returns the restore shell for an addon kind via
// the producer registry. Unknown/unbackable kinds are rejected so the
// caller can return a clear 400 instead of minting a doomed Job. The
// per-kind script downloads the artifact + its sibling manifest, verifies
// the sha256 before applying (aborting on mismatch), and warns-but-
// proceeds when a pre-manifest backup has no manifest.
func restoreScriptForKind(kind string) (string, error) {
	p, ok := backup.NewDefaultRegistry().For(kind)
	if !ok {
		return "", fmt.Errorf("addon kind %q is not restorable", kind)
	}
	return p.RestoreScript(), nil
}

// restoreConnEnv returns the addon connection env the restore Job needs
// for a given kind, sourced from the addon's <release>-conn Secret.
// postgres keeps the exact POSTGRES_* set it always had; mongodb needs
// only the MONGO_URL connection URI.
func restoreConnEnv(kind, releaseName string, external bool) []corev1.EnvVar {
	if kind == "postgres" && external {
		// An external conn is mirrored from the user's Secret and may carry
		// only a DSN; the script restores through it, like the scheduled
		// backup dumps through DATABASE_URL.
		return []corev1.EnvVar{
			{Name: "EXTERNAL_RESTORE", Value: "1"},
			envFromSecretOptional("RESTORE_DIRECT_URL", releaseName+"-conn", "DIRECT_URL"),
			envFromSecretOptional("RESTORE_DATABASE_URL", releaseName+"-conn", "DATABASE_URL"),
		}
	}
	if kind == "mongodb" {
		return []corev1.EnvVar{
			envFromSecret("MONGO_URL", releaseName+"-conn", "MONGO_URL"),
		}
	}
	if isRedisKind(kind) {
		return []corev1.EnvVar{
			envFromSecret("REDIS_HOST", releaseName+"-conn", "REDIS_HOST"),
			envFromSecret("REDIS_PASSWORD", releaseName+"-conn", "REDIS_PASSWORD"),
			envFromSecretOptional("REDIS_SENTINEL_HOST", releaseName+"-conn", "REDIS_SENTINEL_HOST"),
			envFromSecretOptional("REDIS_MASTER_NAME", releaseName+"-conn", "REDIS_MASTER_NAME"),
		}
	}
	if keys := backup.EngineConnKeys(kind); keys != nil {
		env := make([]corev1.EnvVar, len(keys))
		for i, k := range keys {
			env[i] = envFromSecret(k, releaseName+"-conn", k)
		}
		return env
	}
	if kind == "s3" {
		// Root, not the app user: a snapshot can hold buckets besides
		// S3_BUCKET, which the restore may have to create.
		return []corev1.EnvVar{
			envFromSecret("TGT_BUCKET", releaseName+"-conn", "S3_BUCKET"),
			envFromSecret("TGT_ENDPOINT", releaseName+"-conn", "S3_ENDPOINT"),
			envFromSecret("TGT_ACCESS_KEY", releaseName+"-root", "MINIO_ROOT_USER"),
			envFromSecret("TGT_SECRET_KEY", releaseName+"-root", "MINIO_ROOT_PASSWORD"),
		}
	}
	if kind == "mysql" {
		return []corev1.EnvVar{
			envFromSecret("MYSQL_HOST", releaseName+"-conn", "MYSQL_HOST"),
			envFromSecret("MYSQL_USER", releaseName+"-conn", "MYSQL_USER"),
			envFromSecret("MYSQL_DB", releaseName+"-conn", "MYSQL_DB"),
			envFromSecret("MYSQL_PASSWORD", releaseName+"-conn", "MYSQL_PASSWORD"),
		}
	}
	// postgres (default) — source ALL connection parameters from the
	// addon's <release>-conn Secret so the restore Job tracks whatever the
	// chart wrote (same source of truth as the application pods).
	return []corev1.EnvVar{
		envFromSecret("POSTGRES_HOST", releaseName+"-conn", "POSTGRES_HOST"),
		envFromSecret("POSTGRES_USER", releaseName+"-conn", "POSTGRES_USER"),
		envFromSecret("POSTGRES_DB", releaseName+"-conn", "POSTGRES_DB"),
		envFromSecret("POSTGRES_PASSWORD", releaseName+"-conn", "POSTGRES_PASSWORD"),
	}
}

// postgresAdminEnv is the superuser a postgres restore creates the dump's
// untrusted extensions as. Only an appRole addon has the Secret.
func postgresAdminEnv(cr *kube.KusoAddon) []corev1.EnvVar {
	if cr.Spec.Kind != "postgres" || isExternalAddon(cr) || !cr.Spec.AppRole {
		return nil
	}
	return []corev1.EnvVar{
		envFromSecretOptional("POSTGRES_ADMIN_USER", cr.Name+"-admin", "ADMIN_USER"),
		envFromSecretOptional("POSTGRES_ADMIN_PASSWORD", cr.Name+"-admin", "ADMIN_PASSWORD"),
	}
}

// mysqlAdminEnv is the account a mysql restore signs in as when it can: the
// app user cannot create a view, routine, trigger or event whose DEFINER is
// root, nor a trigger at all while binary logging is on, nor raise
// max_allowed_packet for a large row. An addon from before appRole has no
// admin Secret; its root shares the app password.
func mysqlAdminEnv(cr *kube.KusoAddon) []corev1.EnvVar {
	if cr.Spec.Kind != "mysql" || isExternalAddon(cr) {
		return nil
	}
	if cr.Spec.AppRole {
		return []corev1.EnvVar{
			envFromSecretOptional("MYSQL_ADMIN_USER", cr.Name+"-admin", "ADMIN_USER"),
			envFromSecretOptional("MYSQL_ADMIN_PASSWORD", cr.Name+"-admin", "ADMIN_PASSWORD"),
		}
	}
	return []corev1.EnvVar{
		{Name: "MYSQL_ADMIN_USER", Value: "root"},
		envFromSecret("MYSQL_ADMIN_PASSWORD", cr.Name+"-conn", "MYSQL_PASSWORD"),
	}
}

func isRedisKind(kind string) bool { return kind == "redis" || kind == "valkey" }

// redisLoaderImage is the image the destination runs, so a restore loads the
// dump with the same engine and version.
func (h *BackupsHandler) redisLoaderImage(ctx context.Context, ns string, dest *kube.KusoAddon) (string, error) {
	sts, err := h.Kube.Clientset.AppsV1().StatefulSets(ns).Get(ctx, dest.Name, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read %s: %w", dest.Name, err)
	}
	for _, c := range sts.Spec.Template.Spec.Containers {
		if c.Name == dest.Spec.Kind {
			return c.Image, nil
		}
	}
	return "", fmt.Errorf("%s has no %s container", dest.Name, dest.Spec.Kind)
}

// addRedisLoader turns a restore Job's container into the fetch step and
// adds the container that loads what it fetched.
func addRedisLoader(job *batchv1.Job, image string) {
	pod := &job.Spec.Template.Spec
	mount := corev1.VolumeMount{Name: "work", MountPath: backup.RedisWorkDir}
	fetch := pod.Containers[0]
	fetch.Name = "fetch"
	fetch.VolumeMounts = append(fetch.VolumeMounts, mount)
	pod.InitContainers = append(pod.InitContainers, fetch)
	load := corev1.Container{
		Name: "restore", Image: image, ImagePullPolicy: corev1.PullIfNotPresent,
		Command: []string{"sh", "-c"}, Args: []string{backup.RedisLoadScript},
		VolumeMounts: []corev1.VolumeMount{mount},
		SecurityContext: &corev1.SecurityContext{
			AllowPrivilegeEscalation: ptrBool(false),
			RunAsNonRoot:             ptrBool(true),
			RunAsUser:                ptrInt64(999),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		},
	}
	for _, e := range fetch.Env {
		if strings.HasPrefix(e.Name, "REDIS_") {
			load.Env = append(load.Env, e)
		}
	}
	pod.Containers = []corev1.Container{load}
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: "work", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
}

// restoreS3Env returns the S3 credential env shared by all restore kinds.
//
// bucketOverride is the SOURCE addon's per-addon bucket (empty when it
// uses the instance-wide one). It must come from the source, not the
// destination: `--into` restores a sibling from the source's artifact,
// and the two addons can have different buckets. Getting this backwards
// makes a restore read from a bucket the dump was never written to,
// which surfaces as "key not found" mid-incident.
func restoreS3Env(bucketOverride string) []corev1.EnvVar {
	return restoreS3EnvFrom(backupSecretName, bucketOverride)
}

// restoreS3EnvFrom is restoreS3Env reading the storage settings from
// secret (a project's scoped kuso-backup-s3-<project>, same keys).
func restoreS3EnvFrom(secret, bucketOverride string) []corev1.EnvVar {
	bucketEnv := envFromSecret("BUCKET", secret, "bucket")
	if bucketOverride != "" {
		bucketEnv = corev1.EnvVar{Name: "BUCKET", Value: bucketOverride}
	}
	return []corev1.EnvVar{
		bucketEnv,
		envFromSecret("S3_ENDPOINT", secret, "endpoint"),
		envFromSecret("AWS_ACCESS_KEY_ID", secret, "accessKeyId"),
		envFromSecret("AWS_SECRET_ACCESS_KEY", secret, "secretAccessKey"),
		envFromSecretOptional("AWS_SESSION_TOKEN", secret, "sessionToken"),
		envFromSecretOptional("AWS_DEFAULT_REGION", secret, "region"),
	}
}

// restoreCredentialSecret names the Secret a restore Job in ns reads its
// backup storage from: the project's rendered kuso-backup-s3-<project>
// when present, else the shared Secret, mirrored into a project
// namespace first. That mirror is the same persistent copy the heal sweep
// keeps for unscoped projects' CronJobs, so it is not tied to the Job.
//
// A scoped key reaches only <project>/, so an instance tenant's dump (under
// the instance addon's prefix) needs the bucket-wide key: that copy is
// named after the Job and reported as owned (ownedCopy) so the caller ties
// it to the Job, and it goes when the Job's TTL reaps it.
func (h *BackupsHandler) restoreCredentialSecret(ctx context.Context, ns, project, jobName string, needsSharedKey bool) (name string, ownedCopy bool, err error) {
	scoped, err := h.Kube.ProjectBackupSecretIn(ctx, ns, project)
	if err != nil {
		return "", false, err
	}
	if scoped != "" && !needsSharedKey {
		return scoped, false, nil
	}
	if scoped != "" {
		name = jobName + "-s3"
		if err := h.copyBackupSecret(ctx, ns, name); err != nil {
			return "", false, err
		}
		return name, true, nil
	}
	if ns != h.Namespace {
		if err := h.mirrorBackupSecret(ctx, ns); err != nil {
			return "", false, err
		}
	}
	return backupSecretName, false, nil
}

// copyBackupSecret writes the shared backup Secret's data into ns as name.
func (h *BackupsHandler) copyBackupSecret(ctx context.Context, ns, name string) error {
	src, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %s not found in %s", addons.ErrNotFound, backupSecretName, h.Namespace)
	}
	if err != nil {
		return fmt.Errorf("read source secret: %w", err)
	}
	dst := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/managed-by": "kuso-server"}},
		Type: src.Type,
		Data: src.Data,
	}
	if _, err := h.Kube.Clientset.CoreV1().Secrets(ns).Create(ctx, dst, metav1.CreateOptions{}); err != nil {
		return fmt.Errorf("copy backup secret: %w", err)
	}
	return nil
}

// adoptJobSecret makes a per-Job Secret cascade-delete with the Job.
func (h *BackupsHandler) adoptJobSecret(ctx context.Context, ns string, job *batchv1.Job, name string) {
	patch := fmt.Sprintf(`{"metadata":{"ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","name":%q,"uid":%q}]}}`, job.Name, job.UID)
	if _, err := h.Kube.Clientset.CoreV1().Secrets(ns).Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		h.Logger.Warn("backup: adopt restore credential copy", "job", job.Name, "err", err)
	}
}

// mirrorBackupSecret copies the home-namespace kuso-backup-s3 Secret
// into a target (project execution) namespace so a restore Job running
// there can resolve its BUCKET/S3_ENDPOINT/AWS-credential env refs. The
// secret is only ever written into the home namespace by SetSettings, so
// without this a restore Job in a per-project namespace fails
// CreateContainerConfigError and (BackoffLimit=0) silently never runs.
//
// Idempotent: updates the mirror's data in place when it already exists.
// Fresh ObjectMeta is built (no resourceVersion/uid/namespace carried
// over) so the create/update is clean. Returns addons.ErrNotFound when
// the source secret doesn't exist in the home namespace, so the caller
// can surface "backups not configured" instead of minting a doomed Job.
func (h *BackupsHandler) mirrorBackupSecret(ctx context.Context, ns string) error {
	src, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return fmt.Errorf("%w: %s not found in %s", addons.ErrNotFound, backupSecretName, h.Namespace)
	}
	if err != nil {
		return fmt.Errorf("read source secret: %w", err)
	}
	data := make(map[string][]byte, len(src.Data))
	for k, v := range src.Data {
		data[k] = v
	}
	secrets := h.Kube.Clientset.CoreV1().Secrets(ns)
	if existing, gerr := secrets.Get(ctx, backupSecretName, metav1.GetOptions{}); gerr == nil {
		existing.Data = data
		if _, uerr := secrets.Update(ctx, existing, metav1.UpdateOptions{}); uerr != nil {
			return fmt.Errorf("update mirrored secret: %w", uerr)
		}
		return nil
	} else if !apierrors.IsNotFound(gerr) {
		return fmt.Errorf("check mirrored secret: %w", gerr)
	}
	dst := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      backupSecretName,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by": "kuso-server",
				"kuso.sislelabs.com/mirror-of": h.Namespace,
			},
		},
		Type: src.Type,
		Data: data,
	}
	if _, cerr := secrets.Create(ctx, dst, metav1.CreateOptions{}); cerr != nil && !apierrors.IsAlreadyExists(cerr) {
		return fmt.Errorf("create mirrored secret: %w", cerr)
	}
	return nil
}

// s3Client builds an aws-sdk-v2 S3 client from the kuso-backup-s3
// Secret. Returns ErrNotFound when the secret is missing so the
// handler can return 503 with a friendly message.
//
// The returned bucket is the INSTANCE-wide one. Callers acting on a
// specific addon must resolve the effective bucket with
// (*kube.KusoAddon).BackupBucket, so a per-addon override is honoured
// on read as well as write — otherwise list/download/restore would
// look in the instance bucket for artifacts the CronJob wrote
// elsewhere, and silently find nothing.
var errBackupNotConfigured = errors.New("backup not configured")

func (h *BackupsHandler) s3Client(ctx context.Context) (*s3.Client, string, error) {
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, "", fmt.Errorf("%w: PUT /api/admin/backup-settings first", errBackupNotConfigured)
	}
	if err != nil {
		return nil, "", err
	}
	cli, err := newBackupS3Client(ctx, string(sec.Data["endpoint"]), string(sec.Data["region"]),
		string(sec.Data["accessKeyId"]), string(sec.Data["secretAccessKey"]))
	if err != nil {
		return nil, "", err
	}
	return cli, string(sec.Data["bucket"]), nil
}

// HeadBackupBucket checks that the key can sign requests for bucket and
// reach it.
func HeadBackupBucket(ctx context.Context, endpoint, region, accessKeyID, secretAccessKey, bucket string) error {
	cli, err := newBackupS3Client(ctx, endpoint, region, accessKeyID, secretAccessKey)
	if err != nil {
		return err
	}
	_, err = cli.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)})
	return err
}

// newBackupS3Client builds an S3 client for an admin-supplied endpoint.
func newBackupS3Client(ctx context.Context, endpoint, region, akid, skey string) (*s3.Client, error) {
	return backupscope.NewS3Client(ctx, nil, endpoint, region, akid, skey, "")
}

func backupCtx(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), 15*time.Second)
}

func envFromSecret(name, secretName, key string) corev1.EnvVar {
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
				Key:                  key,
			},
		},
	}
}

func envFromSecretOptional(name, secretName, key string) corev1.EnvVar {
	opt := true
	return corev1.EnvVar{
		Name: name,
		ValueFrom: &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
				Key:                  key,
				Optional:             &opt,
			},
		},
	}
}

// ---------- SQL browser ---------------------------------------------

// pgConn dials the addon's postgres using credentials from its
// connection Secret (<release>-conn). Returns a *sql.DB the caller
// must Close. Adds a 5s connect timeout so a wedged addon can't hang
// the request.
// validDBName is what kuso itself names an instance tenant's database.
var validDBName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_$]{0,62}$`)

// pgTarget is everything pgConn needs to dial an addon: the resolved CR,
// its execution namespace, and connection parameters from the -conn
// Secret with the host already qualified for kuso-server's namespace.
type pgTarget struct {
	cr                           *kube.KusoAddon
	ns                           string
	host, port, user, pass, name string
}

func (h *BackupsHandler) pgTarget(ctx context.Context, project, addon, database string) (pgTarget, error) {
	// addon may arrive as either the short name ("pg") or the
	// fully-qualified CR name ("e2e-test-pg"); both are valid URL
	// args. ownedAddon collapses to the canonical form (so we don't
	// end up looking for "e2e-test-e2e-test-pg-conn"), verifies the
	// CR belongs to this project, and yields the namespace its -conn
	// Secret actually lives in.
	cr, ns, err := h.ownedAddon(ctx, project, addon)
	if err != nil {
		return pgTarget{}, err
	}
	releaseName := cr.Name
	connSecret := addons.ConnSecretName(releaseName)
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecret, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return pgTarget{}, fmt.Errorf("addon %s/%s has no -conn secret", project, addon)
	}
	if err != nil {
		return pgTarget{}, err
	}
	t := pgTarget{cr: cr, ns: ns, host: releaseName + "-postgresql", port: "5432", user: "kuso", name: "kuso"}
	if v, ok := sec.Data["POSTGRES_HOST"]; ok && len(v) > 0 {
		t.host = string(v)
	}
	hostNS := ns
	if isInstanceAddon(cr) {
		// The shared instance server's Service is in the home namespace.
		hostNS = h.Namespace
	}
	t.host = addons.QualifyInClusterHost(t.host, hostNS)
	if v, ok := sec.Data["POSTGRES_PORT"]; ok && len(v) > 0 {
		t.port = string(v)
	}
	if v, ok := sec.Data["POSTGRES_USER"]; ok && len(v) > 0 {
		t.user = string(v)
	}
	if v, ok := sec.Data["POSTGRES_DB"]; ok && len(v) > 0 {
		t.name = string(v)
	}
	t.pass = string(sec.Data["POSTGRES_PASSWORD"])
	if t.pass == "" {
		if cr.Spec.Kind != "postgres" {
			return pgTarget{}, fmt.Errorf("%w for %s addons", errSQLUnsupported, cr.Spec.Kind)
		}
		return pgTarget{}, errors.New("addon -conn secret missing POSTGRES_PASSWORD")
	}
	// Optional logical-database override (multi-DB servers: one addon
	// hosting a database per tenant). The conn secret's credentials are
	// the server admin, so they can browse every logical DB.
	if database != "" {
		if !dumpedDBName("postgres", database) {
			return pgTarget{}, fmt.Errorf("invalid database name %q", database)
		}
		// An instance addon's credentials are a tenant role on a shared
		// server, not a server admin: its only database is its own.
		if isInstanceAddon(cr) && database != t.name {
			return pgTarget{}, fmt.Errorf("addon %s/%s is a database on the shared instance server; only %q can be browsed", project, addon, t.name)
		}
		t.name = database
	}
	return t, nil
}

// databaseDown says why an addon with a live rollup has no ready pod, ""
// when it has one or nothing is known.
func databaseDown(status map[string]any) string {
	pods, ok := status["pods"].(map[string]any)
	if !ok || pods["ready"] != 0 {
		return ""
	}
	detail, _ := status["stateDetail"].(string)
	return detail
}

// pgAccess picks the role pgConn connects as on a dedicated addon.
type pgAccess int

const (
	pgRead     pgAccess = iota // kuso_reader: SELECT only
	pgRowWrite                 // kuso_browser: the row editor's DML
)

func (h *BackupsHandler) pgConn(ctx context.Context, project, addon, database string, access pgAccess) (*sql.DB, error) {
	t, err := h.pgTarget(ctx, project, addon, database)
	if err != nil {
		return nil, err
	}
	cr, ns, releaseName := t.cr, t.ns, t.cr.Name
	if why := databaseDown(h.Addons.WithLiveStatus([]kube.KusoAddon{*cr})[0].Status); why != "" {
		return nil, fmt.Errorf("the database isn't running: %s", why)
	}
	host, port, user, pass, dbName := t.host, t.port, t.user, t.pass, t.name
	// SQL-browser connections use a dedicated NOSUPERUSER login role
	// (kuso_browser) rather than the addon's admin user (kuso, which the
	// stock postgres image makes a superuser). A superuser can run
	// `COPY … TO PROGRAM` (shell exec) and pg_read_file regardless of any
	// query denylist — the browser role can't, because it lacks
	// pg_execute_server_program / pg_read_server_files membership. The
	// role is provisioned lazily on first use (below), granted read+DML
	// on the app schema so the browser still works, and shares the same
	// password. This is the authoritative CRIT-2 fix; blockedSQLBuiltin
	// is defense in depth on top of it.
	//
	// FAIL CLOSED: if the NOSUPERUSER role can't be provisioned, refuse
	// the connection instead of falling back to the addon's admin user.
	//
	// The previous behaviour degraded to the superuser and relied on the
	// statement denylist alone. That's not equivalent: a superuser
	// session can reach `COPY … TO PROGRAM` and pg_read_file, which is
	// shell execution inside the addon pod, and the denylist is a
	// string-matching layer that was only ever meant as defense in depth
	// *on top of* the role. Worse, the degraded path was reachable by
	// making provisioning fail, which turned a provisioning error into a
	// privilege upgrade. A broken SQL browser is a far better outcome
	// than a superuser console.
	sslMode := browserSSLMode(cr)

	// External managed database: the supplied role is already NOSUPERUSER and
	// cannot CREATE ROLE, so there is nothing to drop privileges from and no
	// way to provision kuso_browser. Connect as the supplied user.
	//
	// Instance addon: a database on the shared instance server. Its conn role
	// is a per-database NOSUPERUSER login, so it already is the restricted
	// role; a server-wide kuso_browser there would span every tenant. The
	// session is still checked, and refused if the role turns out privileged.
	//
	// Both connect as the app's own role, which can write: reads there rely
	// on the READ ONLY transaction and blockedSQLBuiltin, not on a role.
	if !needsBrowserRole(cr) {
		db, err := pgOpenAsWithSSL(host, port, user, pass, dbName, sslMode)
		if err != nil {
			return nil, err
		}
		if perr := db.PingContext(ctx); perr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("SQL browser unavailable: could not connect to the database: %w", perr)
		}
		if isInstanceAddon(cr) {
			if rerr := requireUnprivilegedRole(ctx, db); rerr != nil {
				_ = db.Close()
				h.Logger.Error("sql-browser: instance addon role is privileged — refusing",
					"project", project, "addon", addon, "err", rerr)
				return nil, fmt.Errorf("SQL browser unavailable: %w", rerr)
			}
		}
		return db, nil
	}

	role, ensure := addons.ReaderRole, h.Addons.EnsureReaderRole
	if access == pgRowWrite {
		role, ensure = addons.BrowserRole, h.Addons.EnsureBrowserRole
	}
	if err := ensure(ctx, ns, releaseName, user, pass, dbName); err != nil {
		h.Logger.Error("sql-browser: could not provision NOSUPERUSER role — refusing to open the browser as the addon superuser",
			"project", project, "addon", addon, "role", role, "err", err)
		return nil, fmt.Errorf("SQL browser unavailable: the restricted %s role could not be provisioned on this addon (refusing to fall back to the superuser account)",
			role)
	}

	db, err := pgOpenAsWithSSL(host, port, role, pass, dbName, sslMode)
	if err != nil {
		return nil, err
	}
	// Same rule if the role exists but can't authenticate — no silent
	// downgrade to the admin account.
	if perr := db.PingContext(ctx); perr != nil {
		_ = db.Close()
		h.Logger.Error("sql-browser: restricted role unusable — refusing to open the browser as the addon superuser",
			"project", project, "addon", addon, "role", role, "err", perr)
		return nil, fmt.Errorf("SQL browser unavailable: the restricted %s role could not connect (refusing to fall back to the superuser account)",
			role)
	}
	return db, nil
}

// needsBrowserRole reports whether the SQL browser must go through the
// restricted kuso_browser role.
//
// It must, for every addon kuso provisions: the chart's `kuso` user is a
// superuser on the stock postgres image, so a browser session could reach
// COPY … TO PROGRAM and pg_read_file — shell execution inside the pod.
//
// An external managed database is the opposite case. The credentials kuso
// holds are an ordinary login role with no superuser bit to abuse, and
// providers withhold CREATEROLE, so provisioning cannot succeed. Keeping the
// requirement there doesn't harden anything; it just makes the browser
// permanently unavailable.
//
// An instance addon is the same shape: its conn role is a per-database
// NOSUPERUSER login on the shared instance server (see
// addons.provisionInstanceAddonDB), and the one global kuso_browser role
// can't be scoped to a single tenant's database there.
func needsBrowserRole(addon *kube.KusoAddon) bool {
	if addon == nil {
		return true
	}
	return !isExternalAddon(addon) && !isInstanceAddon(addon)
}

func isExternalAddon(addon *kube.KusoAddon) bool {
	return addon != nil && addon.Spec.External != nil && addon.Spec.External.SecretName != ""
}

func isInstanceAddon(addon *kube.KusoAddon) bool {
	return addon != nil && addon.Spec.UseInstanceAddon != ""
}

// privilegedRoleQuery is true when the session role is privileged. rolsuper
// is implied by pg_has_role (a superuser is a member of every role) but
// stays explicit so the check doesn't hinge on that rule.
const privilegedRoleQuery = `
SELECT r.rolsuper OR r.rolcreaterole
    OR pg_has_role(current_user, 'pg_execute_server_program', 'MEMBER')
    OR pg_has_role(current_user, 'pg_read_server_files', 'MEMBER')
    OR pg_has_role(current_user, 'pg_write_server_files', 'MEMBER')
  FROM pg_roles r WHERE r.rolname = current_user`

// requireUnprivilegedRole refuses a session whose role could reach the
// server's filesystem or other roles: superuser, CREATEROLE, or membership
// in the pg_*_server_* roles that unlock COPY … PROGRAM / pg_read_file.
func requireUnprivilegedRole(ctx context.Context, db *sql.DB) error {
	var privileged bool
	err := db.QueryRowContext(ctx, privilegedRoleQuery).Scan(&privileged)
	if err != nil {
		return fmt.Errorf("could not verify the connection role is unprivileged: %w", err)
	}
	if privileged {
		return errors.New("the addon's role has superuser-level privileges; refusing to open the browser with it")
	}
	return nil
}

// browserSSLMode picks the wire mode for a browser connection. The in-cluster
// addon serves plaintext unless spec.tls=require; managed providers refuse
// plaintext outright, so external always encrypts.
func browserSSLMode(addon *kube.KusoAddon) string {
	if addon == nil {
		return "disable"
	}
	if isExternalAddon(addon) {
		return "require"
	}
	if addon.Spec.TLS == "require" {
		return "require"
	}
	return "disable"
}

func pgDSN(host, port, user, pass, dbName, sslMode string) string {
	quote := func(v string) string {
		return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(v) + "'"
	}
	return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=%s connect_timeout=5",
		quote(host), quote(port), quote(user), quote(pass), quote(dbName), sslMode)
}

func pgOpenAsWithSSL(host, port, user, pass, dbName, sslMode string) (*sql.DB, error) {
	dsn := pgDSN(host, port, user, pass, dbName, sslMode)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db, nil
}

// SQLTables returns the schema → table list for the addon's
// database. Filters out pg_catalog + information_schema; users want
// their tables, not the postgres internals.
func (h *BackupsHandler) SQLTables(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if !requireEnvScope(ctx, w, project, addonEnvTargets(h.Kube, h.Namespace, project, addon)) {
		return
	}
	// The SQL browser can SELECT any row — including secret-bearing app
	// tables (users.password_hash, tokens, etc.). That's the same class
	// of leak as reading env values, so it's ADMIN-ONLY in role-system v2.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanRunSQL(ctx, h.DB, project) {
		refuseSQL(ctx, w, h.DB, project, "the SQL browser")
		return
	}

	// ClickHouse: list database.table via system.tables (CH's "schema" is a
	// database). Skip the CH internal databases.
	if info, isCH, cerr := h.clickhouseConnInfo(ctx, project, addon); cerr == nil && isCH {
		res, err := h.chSelect(ctx, info,
			`SELECT database, name FROM system.tables
			 WHERE database NOT IN ('system','INFORMATION_SCHEMA','information_schema')
			 ORDER BY database, name`)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "query: "+err.Error())
			return
		}
		type row struct {
			Schema string `json:"schema"`
			Name   string `json:"name"`
		}
		out := make([]row, 0, len(res.Rows))
		for _, r := range res.Rows {
			if len(r) >= 2 {
				out = append(out, row{Schema: r[0], Name: r[1]})
			}
		}
		writeJSON(w, http.StatusOK, out)
		return
	}

	conn, err := h.pgConn(ctx, project, addon, r.URL.Query().Get("database"), pgRead)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	defer conn.Close()

	rows, err := conn.QueryContext(ctx, `
		SELECT table_schema, table_name
		FROM information_schema.tables
		WHERE table_schema NOT IN ('pg_catalog', 'information_schema')
		  AND table_type = 'BASE TABLE'
		ORDER BY table_schema, table_name
	`)
	if err != nil {
		writeErr(w, http.StatusBadGateway, "query: "+err.Error())
		return
	}
	defer rows.Close()
	type row struct {
		Schema string `json:"schema"`
		Name   string `json:"name"`
	}
	out := make([]row, 0, 64)
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.Schema, &r.Name); err != nil {
			continue
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusBadGateway, "query: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// sqlDeniedTokenRe matches the high-blast-radius Postgres primitives as
// whole tokens (word-boundaried), so `COPY` followed by ANY whitespace,
// a comment, or an open paren is caught — not just `copy ` with a
// literal trailing space (the historical bypass: `COPY\t(SELECT 1) TO
// PROGRAM …` contained no "copy " substring and slipped through).
var sqlDeniedTokenRe = regexp.MustCompile(`(?i)\b(copy|pg_read_file|pg_read_binary_file|pg_ls_dir|pg_stat_file|lo_import|lo_export|lo_from_bytea|dblink|dblink_connect|dblink_exec|pg_logfile_rotate|pg_reload_conf|pg_terminate_backend|pg_cancel_backend|pg_(?:try_)?advisory_(?:xact_)?lock(?:_shared)?)\b`)

// sqlUnicodeEscapeRe matches U&"…" and U&'…', which can spell a denied
// function name without its letters appearing in the query.
var sqlUnicodeEscapeRe = regexp.MustCompile(`(?i)\bu&["']`)

// blockedSQLBuiltin rejects queries that reach Postgres' file / network
// / process primitives, which a read-only TX does NOT stop (a SELECT
// pg_read_file(...) is a read; COPY (SELECT …) TO PROGRAM forks a shell
// but is "read-only" as far as the transaction is concerned). This is
// DEFENSE IN DEPTH — the authoritative barrier is that the browser
// connects as a NOSUPERUSER role without pg_execute_server_program /
// pg_read_server_files membership (see addon chart), so COPY … TO/FROM
// PROGRAM and pg_read_file are denied by Postgres regardless. This
// filter is the belt to that role's braces.
//
// We normalize before matching: strip comments, then token-match on word
// boundaries. A bare substring scan (the previous implementation) was
// evadable with a tab/newline/comment/paren after the keyword.
func blockedSQLBuiltin(q string) string {
	scrubbed, _ := sqlCode(q, dialectPostgres)
	if sqlUnicodeEscapeRe.MatchString(scrubbed) {
		return "Unicode-escaped names or strings (U&)"
	}
	if m := sqlDeniedTokenRe.FindString(scrubbed); m != "" {
		m = strings.ToLower(m)
		if strings.Contains(m, "advisory") {
			return "advisory locks, which can outlive the query and block the app"
		}
		switch m {
		case "copy":
			return "COPY (filesystem / TO PROGRAM / outbound)"
		case "dblink", "dblink_connect", "dblink_exec":
			return "outbound network (dblink)"
		case "lo_import", "lo_export", "lo_from_bytea":
			return "large-object filesystem access"
		case "pg_logfile_rotate", "pg_reload_conf":
			return "server-control function"
		case "pg_terminate_backend", "pg_cancel_backend":
			return "ending or cancelling other connections"
		default:
			return "filesystem access (" + m + ")"
		}
	}
	return ""
}

// sqlTxControlRe matches a statement that starts with transaction or
// session-characteristics control. Even as a lone statement these could end
// the read-only transaction or flip the session to read-write; the single-
// statement rule in runReadOnlyPGQuery is the real barrier, this is the belt.
var sqlTxControlRe = regexp.MustCompile(`(?i)^\s*(begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set\s+transaction|set\s+session|reset|discard)\b`)

func blockedSQLTxControl(q string) string {
	if code, _ := sqlCode(q, dialectPostgres); sqlTxControlRe.MatchString(code) {
		return "transaction or session control is not allowed in the read-only runner"
	}
	return ""
}

// SQLQueryRequest is the body of POST /sql/query. We accept a raw
// SQL string but enforce read-only at runtime, not on the parsed
// statement — that's defence in depth against drivers that quietly
// support multi-statement strings.
type SQLQueryRequest struct {
	Query string `json:"query"`
	Limit int    `json:"limit,omitempty"`
}

// SQLQueryResponse is intentionally simple: a string column header
// list + rows of strings. We render numbers/dates as their pg
// text representation so the client doesn't have to deal with
// driver type ambiguity. Trade-off: bigints lose precision in JSON,
// but the user is browsing, not aggregating.
type SQLQueryResponse struct {
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	// Nulls parallels Rows: true where the cell is SQL NULL, which Rows
	// renders as "" and so can't tell apart from an empty string.
	Nulls [][]bool `json:"nulls"`
	// Types parallels Columns: the database's name for each column's type
	// (Postgres "INT8", "BOOL", "NUMERIC"; ClickHouse "UInt64", "Bool"), so
	// a client can turn the string cells back into numbers and booleans.
	Types     []string `json:"types,omitempty"`
	Truncated bool     `json:"truncated"`
	Elapsed   string   `json:"elapsed"`
}

func (h *BackupsHandler) SQLQuery(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	addon := chi.URLParam(r, "addon")

	if !requireEnvScope(r.Context(), w, project, addonEnvTargets(h.Kube, h.Namespace, project, addon)) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	// Admin-only — read-only is enforced inside the tx, but a
	// SELECT on `users.password_hash` is plenty bad on its own. Same
	// secret-bearing-read boundary as env values / shell in v2.
	// Checked before the body, so a caller without the role learns nothing
	// from a validation error.
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	if !callerCanRunSQL(ctx, h.DB, project) {
		refuseSQL(ctx, w, h.DB, project, "the SQL browser")
		return
	}

	var req SQLQueryRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad request: "+err.Error())
		return
	}
	if req.Query == "" {
		writeErr(w, http.StatusBadRequest, "query required")
		return
	}
	limit := req.Limit
	if limit <= 0 || limit > 1000 {
		limit = 100
	}

	// ClickHouse addons don't use the Postgres path (no read-only tx /
	// information_schema). Detect by the conn secret and run over the CH HTTP
	// interface with readonly mode + a CH-specific builtin denylist.
	if info, isCH, cerr := h.clickhouseConnInfo(ctx, project, addon); cerr == nil && isCH {
		if reason := blockedClickHouseBuiltin(req.Query); reason != "" {
			writeErr(w, http.StatusForbidden, "query rejected: "+reason)
			return
		}
		h.auditSQLQuery(ctx, r, project, addon, req.Query, true)
		start := time.Now()
		out, status, err := h.runClickHouseQuery(ctx, info, req.Query, limit)
		if err != nil {
			writeErr(w, status, err.Error())
			return
		}
		out.Elapsed = time.Since(start).Round(time.Millisecond).String()
		writeJSON(w, http.StatusOK, out)
		return
	}

	// Reject queries that hit Postgres' file/network/process built-ins.
	// Read-only TX prevents writes but pg_read_file / pg_ls_dir /
	// dblink / lo_import etc. are all SELECT-shaped on a misconfigured
	// server (superuser DB user, or grants the operator forgot). Cheap
	// substring scan; defence-in-depth on top of role privileges.
	if reason := blockedSQLBuiltin(req.Query); reason != "" {
		writeErr(w, http.StatusForbidden, "query rejected: "+reason)
		return
	}
	if reason := blockedSQLTxControl(req.Query); reason != "" {
		writeErr(w, http.StatusForbidden, "query rejected: "+reason)
		return
	}
	conn, err := h.pgConn(ctx, project, addon, r.URL.Query().Get("database"), pgRead)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	defer conn.Close()

	start := time.Now()
	h.auditSQLQuery(ctx, r, project, addon, req.Query, false)
	out, status, err := runReadOnlyPGQuery(ctx, conn, req.Query, limit)
	if err != nil {
		writeErr(w, status, err.Error())
		return
	}
	out.Elapsed = time.Since(start).Round(time.Millisecond).String()
	writeJSON(w, http.StatusOK, out)
}

// runReadOnlyPGQuery runs one user statement inside a read-only transaction
// with a statement timeout. The statement is prepared, so it travels over
// the extended query protocol: Postgres refuses a Parse holding more than one
// command. Over the simple protocol (what lib/pq uses for an argument-less
// query) `COMMIT; DROP TABLE t` would end the read-only transaction and run
// the DROP in autocommit.
func runReadOnlyPGQuery(ctx context.Context, conn *sql.DB, query string, limit int) (SQLQueryResponse, int, error) {
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET LOCAL statement_timeout = '5s'"); err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, fmt.Errorf("set timeout: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, query)
	if err != nil {
		return SQLQueryResponse{}, http.StatusUnprocessableEntity, err
	}
	defer stmt.Close()
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return SQLQueryResponse{}, http.StatusUnprocessableEntity, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return SQLQueryResponse{}, http.StatusBadGateway, fmt.Errorf("columns: %w", err)
	}
	if cols == nil {
		cols = []string{} // SET etc. have no columns; clients expect [] not null
	}
	out := SQLQueryResponse{Columns: cols, Rows: make([][]string, 0, limit), Nulls: make([][]bool, 0, limit)}
	dbTypes := columnTypeNames(rows, len(cols))
	if len(cols) > 0 {
		out.Types = dbTypes
	}
	for rows.Next() {
		if len(out.Rows) >= limit {
			out.Truncated = true
			break
		}
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			continue
		}
		row := make([]string, len(cols))
		nulls := make([]bool, len(cols))
		for i, v := range raw {
			row[i] = stringifyCell(v, dbTypes[i])
			nulls[i] = v == nil
		}
		out.Rows = append(out.Rows, row)
		out.Nulls = append(out.Nulls, nulls)
	}
	if err := rows.Err(); err != nil {
		return SQLQueryResponse{}, http.StatusUnprocessableEntity, err
	}
	return out, http.StatusOK, nil
}

// auditSQLQuery records a raw SQL-runner invocation. The SQL browser is the
// highest-blast-radius read endpoint we expose — admin gates access, but a
// single compromised admin credential reading every row of `users` should
// leave a trail. Shared by the Postgres and ClickHouse query paths.
func (h *BackupsHandler) auditSQLQuery(ctx context.Context, r *http.Request, project, addon, query string, clickhouse bool) {
	if h.Audit == nil {
		return
	}
	uid := ""
	if c, ok := auth.ClaimsFromContext(r.Context()); ok && c != nil {
		uid = c.UserID
	}
	h.Audit.Log(ctx, audit.Entry{
		User:     uid,
		Severity: "info",
		Action:   "addon.sql_query",
		Pipeline: project,
		App:      addon,
		Resource: "kusoaddon",
		Message:  sqlQueryAuditMessage(query, clickhouse),
	})
}

// stringifyCell turns whatever the pg driver returned into a JSON-
// safe string. We don't try to preserve numeric types — the client
// is rendering a table, not feeding the value into a calculation.
// dbType is the driver's type name; the row editor writes the string back,
// so it has to be a form Postgres accepts for that type.
func stringifyCell(v any, dbType string) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case []byte:
		if dbType == "BYTEA" {
			return `\x` + hex.EncodeToString(x)
		}
		return string(x)
	case string:
		return x
	case time.Time:
		if dbType == "TIME" || dbType == "TIMETZ" {
			return formatTimeOfDay(x, dbType == "TIMETZ")
		}
		// Full precision: the row editor sends this string back as the
		// primary key, and Postgres timestamps carry microseconds.
		return x.UTC().Format(time.RFC3339Nano)
	default:
		return fmt.Sprintf("%v", x)
	}
}

// formatTimeOfDay renders the time.Time lib/pq builds for a time column. It
// puts 24:00, which Postgres allows, on the day after its 0000-01-01 base.
func formatTimeOfDay(t time.Time, zoned bool) string {
	clock := t.Format("15:04:05.999999")
	if t.Day() == 2 {
		clock = "24:00:00"
	}
	if !zoned {
		return clock
	}
	if _, offset := t.Zone(); offset%60 != 0 {
		return clock + t.Format("Z07:00:00")
	}
	return clock + t.Format("Z07:00")
}

// columnTypeNames returns the driver's type name of each of the n result
// columns, "" where it can't tell.
func columnTypeNames(rows *sql.Rows, n int) []string {
	out := make([]string, n)
	if cts, err := rows.ColumnTypes(); err == nil && len(cts) == n {
		for i, ct := range cts {
			out[i] = ct.DatabaseTypeName()
		}
	}
	return out
}

// buildRestoreJob renders the restore Job. env carries KEY (the artifact)
// plus the kind-aware connection params and shared S3 creds.
func buildRestoreJob(ns, jobName, project, destAddon, srcAddon, restoreShell string, env []corev1.EnvVar) *batchv1.Job {
	one := int32(1)
	zero := int32(0)
	// BackoffLimit never fires for a pod that can't start (a missing conn
	// key is CreateContainerConfigError forever), so bound the Job's life:
	// it ends Failed instead of Pending with the API having reported 201.
	// Generous, so a large restore isn't cut off; --single-transaction
	// rolls a killed restore back rather than leaving it half-applied.
	deadline := int64(6 * 60 * 60)
	// Reaps the Job, and with it the backup-key copy it owns.
	ttl := int32(7 * 24 * 3600)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			// The project's execution namespace: the <release>-conn
			// Secret the env refs below resolve against is namespace-
			// local, so a Job in the home namespace can't start for
			// projects with a per-project namespace. Matches where the
			// chart's scheduled backup CronJob runs.
			Name:      jobName,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":    "kuso-server",
				"kuso.sislelabs.com/role":         "restore",
				"kuso.sislelabs.com/project":      project,
				"kuso.sislelabs.com/addon":        destAddon,
				"kuso.sislelabs.com/source-addon": srcAddon,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &zero,
			ActiveDeadlineSeconds:   &deadline,
			TTLSecondsAfterFinished: &ttl,
			Completions:             &one,
			Parallelism:             &one,
			Template: corev1.PodTemplateSpec{
				// Same pair the chart's backup CronJob pod carries: the
				// project label puts the pod inside the project netpols so
				// it can reach the destination DB, public egress reaches S3.
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{
						"kuso.sislelabs.com/role":                  "restore",
						"kuso.sislelabs.com/project":               project,
						"kuso.sislelabs.com/network-egress-public": "true",
					},
				},
				Spec: corev1.PodSpec{
					RestartPolicy:                corev1.RestartPolicyNever,
					AutomountServiceAccountToken: ptrBool(false),
					EnableServiceLinks:           ptrBool(false),
					SecurityContext: &corev1.PodSecurityContext{
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:            "restore",
						Image:           backup.Image(),
						ImagePullPolicy: backup.ImagePullPolicy(backup.Image()),
						Command:         []string{"sh", "-c"},
						Args:            []string{restoreShell},
						Env:             env,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: ptrBool(false),
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
					}},
				},
			},
		},
	}
}
