package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

// Backup objects are keyed by name (<project>/<addon>/), and outlive the
// addon. A same-name project or addon created later used to inherit the
// predecessor's dumps: list, download and restore them, and prune them
// (BLOB-3/4). Objects are never moved or rewritten; instead ownership is
// decided per object:
//
//   - an object stamped at or after the live CR's creationTimestamp was
//     written by that CR's CronJob;
//   - an older object belongs to the live CR only when the prefix's owner
//     marker names the CR's UID. The marker is written once, on the
//     first boot after upgrade, for every addon that exists then
//     (ClaimLegacyBackupOwners), so legitimate owners whose CR predates
//     the marker scheme keep their history;
//   - a CR that provably replaced an earlier one of the same identity
//     (kube.AnnotationBackupOwner) also owns what that one owned.
//
// Anything else is a predecessor's data: invisible to the new owner, kept
// in the bucket, and removable only through the audited admin purge. An
// admin can instead hand it to the live addon (AdoptBackups), which is
// the recovery path after a cluster rebuild or an accidental addon delete:
// re-create the addon, adopt, restore.
const (
	backupOwnerMarker     = ".kuso-owner.json"
	backupOwnerClaimsDone = "kuso-meta/backup-owner-claims-v1"
	// backupOwnerSkew tolerates the apiserver clock running ahead of the
	// dump pod's.
	backupOwnerSkew = 2 * time.Minute
)

type backupOwnerRecord struct {
	AddonUID  string    `json:"addonUID"`
	Project   string    `json:"project"`
	Addon     string    `json:"addon"`
	ClaimedAt time.Time `json:"claimedAt"`
}

// The prefix is that of s3 snapshots since they share objects.
var backupStampRe = regexp.MustCompile(`^(?:\.snap-)?(\d{8}T\d{6}Z)`)

// backupObjectTime is when a backup object was taken: the stamp every
// backup key starts with, or the object's LastModified for a key without
// one.
func backupObjectTime(prefix, key string, lastModified time.Time) time.Time {
	rest := strings.TrimPrefix(key, prefix)
	if m := backupStampRe.FindStringSubmatch(rest); m != nil {
		if t, err := time.Parse("20060102T150405Z", m[1]); err == nil {
			return t
		}
	}
	return lastModified
}

// backupOwnership is the per-object ownership rule for one live CR.
type backupOwnership struct {
	since   time.Time
	claimed bool
}

func ownershipFor(owner kube.BackupOwner, marker *backupOwnerRecord) backupOwnership {
	return backupOwnership{
		since:   owner.Since.Add(-backupOwnerSkew),
		claimed: marker != nil && owner.Claims(marker.AddonUID),
	}
}

func (o backupOwnership) owns(taken time.Time) bool {
	return o.claimed || !taken.Before(o.since)
}

type s3ObjectReader interface {
	GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error)
}

func isS3NotFound(err error) bool {
	var nsk *s3types.NoSuchKey
	var nf *s3types.NotFound
	var re *awshttp.ResponseError
	return errors.As(err, &nsk) || errors.As(err, &nf) || (errors.As(err, &re) && re.HTTPStatusCode() == http.StatusNotFound)
}

// readBackupOwner returns the prefix's owner marker, nil when there is none.
func readBackupOwner(ctx context.Context, cli s3ObjectReader, bucket, prefix string) (*backupOwnerRecord, error) {
	out, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(prefix + backupOwnerMarker)})
	if err != nil {
		if isS3NotFound(err) {
			return nil, nil
		}
		return nil, err
	}
	defer out.Body.Close()
	var rec backupOwnerRecord
	if err := json.NewDecoder(io.LimitReader(out.Body, 64*1024)).Decode(&rec); err != nil {
		return nil, fmt.Errorf("parse owner marker: %w", err)
	}
	return &rec, nil
}

// addonBackupOwnership resolves the ownership rule for cr's prefix. A
// marker that can't be read is treated as absent: that only hides
// pre-creation objects, never shows a predecessor's.
func (h *BackupsHandler) addonBackupOwnership(ctx context.Context, cli s3ObjectReader, bucket, prefix string, cr *kube.KusoAddon) backupOwnership {
	marker, err := readBackupOwner(ctx, cli, bucket, prefix)
	if err != nil {
		h.Logger.Warn("backup: read owner marker; showing only objects newer than the addon", "prefix", prefix, "err", err)
	}
	return ownershipFor(kube.BackupOwnerOf(cr), marker)
}

// tenantOwnership is addonBackupOwnership for an instance-shared tenant,
// whose dumps and marker live under the instance addon's prefix.
func (h *BackupsHandler) tenantOwnership(ctx context.Context, cli s3ObjectReader, bucket string, loc *instanceTenantBackupLoc) backupOwnership {
	marker, err := readBackupOwner(ctx, cli, bucket, loc.markerPrefix())
	if err != nil {
		h.Logger.Warn("backup: read tenant owner marker; showing only dumps newer than the addon", "prefix", loc.markerPrefix(), "err", err)
	}
	return ownershipFor(loc.owner, marker)
}

func isOwnerMarkerKey(key string) bool {
	return key == backupOwnerMarker || strings.HasSuffix(key, "/"+backupOwnerMarker)
}

// backupClaimClient is the S3 surface ClaimLegacyBackupOwners needs.
type backupClaimClient interface {
	s3ObjectReader
	s3.ListObjectsV2APIClient
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// ClaimLegacyBackupOwners writes the owner marker for every live addon
// whose prefix already holds backups, once per bucket. It runs at boot;
// after the first successful pass a done-marker makes it a no-op, so an
// addon created later never claims a predecessor's dumps. Nothing is
// moved, renamed or deleted.
func (h *BackupsHandler) ClaimLegacyBackupOwners(ctx context.Context) error {
	cli, bucket, err := h.s3Client(ctx)
	if err != nil {
		return nil // backups not configured: there is nothing to claim
	}
	raw, err := h.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	var crs []kube.KusoAddon
	for i := range raw.Items {
		var a kube.KusoAddon
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw.Items[i].Object, &a); err != nil {
			return fmt.Errorf("decode addon %s: %w", raw.Items[i].GetName(), err)
		}
		crs = append(crs, a)
	}
	return claimLegacyBackupOwners(ctx, cli, bucket, crs, time.Now())
}

func claimLegacyBackupOwners(ctx context.Context, cli backupClaimClient, defaultBucket string, crs []kube.KusoAddon, now time.Time) error {
	if _, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(defaultBucket), Key: aws.String(backupOwnerClaimsDone)}); err == nil {
		return nil
	} else if !isS3NotFound(err) {
		return fmt.Errorf("check claim marker: %w", err)
	}
	for i := range crs {
		cr := &crs[i]
		if cr.Spec.UseInstanceAddon != "" || cr.UID == "" {
			continue // tenants have no prefix of their own
		}
		project := cr.Spec.Project
		if project == "" {
			project = cr.Labels[kube.LabelProject]
		}
		if project == "" {
			continue
		}
		bucket := cr.BackupBucket(defaultBucket)
		prefix := project + "/" + cr.Name + "/"
		page, err := cli.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix), MaxKeys: aws.Int32(1)})
		if err != nil {
			return fmt.Errorf("list %s: %w", prefix, err)
		}
		if len(page.Contents) == 0 {
			continue
		}
		existing, err := readBackupOwner(ctx, cli, bucket, prefix)
		if err != nil {
			return fmt.Errorf("read marker %s: %w", prefix, err)
		}
		if existing != nil {
			continue
		}
		body, _ := json.Marshal(backupOwnerRecord{AddonUID: string(cr.UID), Project: project, Addon: cr.Name, ClaimedAt: now.UTC()})
		if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
			Bucket: aws.String(bucket), Key: aws.String(prefix + backupOwnerMarker),
			Body: strings.NewReader(string(body)), ContentType: aws.String("application/json"),
		}); err != nil {
			return fmt.Errorf("write marker %s: %w", prefix, err)
		}
	}
	_, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(defaultBucket), Key: aws.String(backupOwnerClaimsDone),
		Body: strings.NewReader(now.UTC().Format(time.RFC3339)),
	})
	if err != nil {
		return fmt.Errorf("write claim marker: %w", err)
	}
	return nil
}

// adoptBackupPrefix rewrites prefix's owner marker to name cr, so every
// dump under it, a predecessor's included, becomes cr's. It returns the
// UID the marker named before ("" when there was none).
func adoptBackupPrefix(ctx context.Context, cli backupClaimClient, bucket, prefix, project string, cr *kube.KusoAddon, now time.Time) (string, error) {
	return claimBackupPrefix(ctx, cli, bucket, prefix, backupOwnerRecord{AddonUID: string(cr.UID), Project: project, Addon: cr.Name, ClaimedAt: now.UTC()})
}

func claimBackupPrefix(ctx context.Context, cli backupClaimClient, bucket, prefix string, rec backupOwnerRecord) (string, error) {
	if rec.AddonUID == "" {
		return "", errors.New("owner has no UID")
	}
	prev, err := readBackupOwner(ctx, cli, bucket, prefix)
	if err != nil {
		return "", fmt.Errorf("read owner marker: %w", err)
	}
	body, _ := json.Marshal(rec)
	if _, err := cli.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(prefix + backupOwnerMarker),
		Body: strings.NewReader(string(body)), ContentType: aws.String("application/json"),
	}); err != nil {
		return "", fmt.Errorf("write owner marker: %w", err)
	}
	if prev == nil {
		return "", nil
	}
	return prev.AddonUID, nil
}

// AdoptBackupsRequest names the live addon, or the live environment for its
// volumes' backups, to hand its prefix to. Confirm must echo
// "<project>/<addon or environment>".
type AdoptBackupsRequest struct {
	Project     string `json:"project"`
	Addon       string `json:"addon,omitempty"`
	Environment string `json:"environment,omitempty"`
	Confirm     string `json:"confirm"`
}

// AdoptBackups gives a live addon the dumps a same-name predecessor left
// under <project>/<addon>/ (BLOB-1). Admin-only and audited: a project
// that reuses a deleted project's name must not inherit its data by
// accident.
func (h *BackupsHandler) AdoptBackups(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	var req AdoptBackupsRequest
	if err := decodeStrict(r.Body, &req); err != nil || req.Project == "" || (req.Addon == "") == (req.Environment == "") {
		writeErr(w, http.StatusBadRequest, badBody(err, "project and one of addon or environment required"))
		return
	}
	if name := req.Project + "/" + req.Addon + req.Environment; req.Confirm != name {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("adopting hands every backup under this name to its live owner: set \"confirm\":%q to acknowledge", name))
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	if req.Environment != "" {
		h.adoptVolumeBackups(ctx, w, req)
		return
	}
	cr, ns, err := h.ownedAddon(ctx, req.Project, req.Addon)
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	cli, bucket, err := h.s3Client(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	bucket = cr.BackupBucket(bucket)
	prefix := req.Project + "/" + cr.Name + "/"
	if cr.Spec.UseInstanceAddon != "" {
		loc, err := h.instanceTenantBackups(ctx, ns, cr)
		if err != nil {
			writeErr(w, http.StatusBadGateway, "resolve instance backups: "+err.Error())
			return
		}
		if loc == nil {
			writeErr(w, http.StatusBadRequest, "kuso does not run the shared server of this database, so it has no backups of it")
			return
		}
		prefix = loc.markerPrefix()
		if loc.bucket != "" {
			bucket = loc.bucket
		}
	}
	prev, err := adoptBackupPrefix(ctx, cli, bucket, prefix, req.Project, cr, time.Now())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "critical", Action: "backup.adopt",
			Pipeline: req.Project, App: cr.Name, Resource: "backup",
			Message: fmt.Sprintf("addon %s (uid %s) adopted the backups under s3://%s/%s (previous owner uid %q)", cr.Name, cr.UID, bucket, prefix, prev),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"prefix": prefix, "previousUID": prev})
}

// adoptVolumeBackups gives a live environment the volume backups an earlier
// one of the same name left.
func (h *BackupsHandler) adoptVolumeBackups(ctx context.Context, w http.ResponseWriter, req AdoptBackupsRequest) {
	t, err := h.volumeEnvTarget(ctx, req.Project, req.Environment)
	if apierrors.IsNotFound(err) {
		writeErr(w, http.StatusNotFound, "environment not found")
		return
	}
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	cli, bucket, err := h.s3Client(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	prefix := backup.VolumeEnvPrefix(req.Project, t.Env.Name)
	prev, err := claimBackupPrefix(ctx, cli, bucket, prefix, backupOwnerRecord{AddonUID: string(t.Env.UID), Project: req.Project, Addon: backup.VolumeSegment() + "/" + t.Env.Name, ClaimedAt: time.Now().UTC()})
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User: auditUser(ctx), Severity: "critical", Action: "backup.adopt",
			Pipeline: req.Project, App: t.Env.Name, Resource: "backup",
			Message: fmt.Sprintf("environment %s (uid %s) adopted the volume backups under s3://%s/%s (previous owner uid %q)", t.Env.Name, t.Env.UID, bucket, prefix, prev),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"prefix": prefix, "previousUID": prev})
}

// readBackupKey returns the encryption key, "" when the Secret doesn't
// exist (backups taken before encryption shipped).
func (h *BackupsHandler) readBackupKey(ctx context.Context, ns, name string) (string, error) {
	sec, err := h.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read backup key %s/%s: %w", ns, name, err)
	}
	return string(sec.Data[backup.KeySecretKey]), nil
}

// restoreKeyEnv returns the BACKUP_ENCRYPTION_KEY env for a restore Job
// of key. The key Secret normally sits beside the Job; an instance
// tenant's dumps were encrypted with the instance addon's key, which
// lives in the home namespace, so its value is returned as copyVal for
// the caller to write into a Secret the Job owns (createRestoreKeyCopy).
// Optional otherwise: a dump taken before encryption shipped needs no key.
func (h *BackupsHandler) restoreKeyEnv(ctx context.Context, ns, jobName, project, key string, tenantLoc *instanceTenantBackupLoc) (env corev1.EnvVar, copyVal string, err error) {
	if tenantLoc == nil {
		seg, _, _ := strings.Cut(strings.TrimPrefix(key, project+"/"), "/")
		return envFromSecretOptional("BACKUP_ENCRYPTION_KEY", backup.KeySecretName(seg), backup.KeySecretKey), "", nil
	}
	if tenantLoc.keyNS == ns {
		return envFromSecretOptional("BACKUP_ENCRYPTION_KEY", tenantLoc.keyName, backup.KeySecretKey), "", nil
	}
	val, err := h.readBackupKey(ctx, tenantLoc.keyNS, tenantLoc.keyName)
	if err != nil {
		return corev1.EnvVar{}, "", err
	}
	copyName := jobName + "-key"
	if val == "" {
		return envFromSecretOptional("BACKUP_ENCRYPTION_KEY", copyName, backup.KeySecretKey), "", nil
	}
	return envFromSecret("BACKUP_ENCRYPTION_KEY", copyName, backup.KeySecretKey), val, nil
}

type s3ObjectHeader interface {
	HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error)
}

// backupKeyTime is backupObjectTime for a single key, asking S3 for
// LastModified only when the key carries no stamp.
func backupKeyTime(ctx context.Context, cli s3ObjectHeader, bucket, prefix, key string) (time.Time, error) {
	if t := backupObjectTime(prefix, key, time.Time{}); !t.IsZero() {
		return t, nil
	}
	out, err := cli.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		return time.Time{}, err
	}
	return aws.ToTime(out.LastModified), nil
}

// restoreKeyOwned returns (0, "") when key is a dump the caller's project
// currently owns, else the HTTP status and message to refuse with.
func (h *BackupsHandler) restoreKeyOwned(ctx context.Context, project, key string, tenantLoc *instanceTenantBackupLoc) (int, string) {
	cli, defBucket, err := h.s3Client(ctx)
	if err != nil {
		return http.StatusServiceUnavailable, err.Error()
	}
	if tenantLoc != nil {
		bucket := defBucket
		if tenantLoc.bucket != "" {
			bucket = tenantLoc.bucket
		}
		t, err := backupKeyTime(ctx, cli, bucket, tenantLoc.prefix, key)
		if err != nil {
			return http.StatusBadGateway, "stat backup: " + err.Error()
		}
		if !h.tenantOwnership(ctx, cli, bucket, tenantLoc).owns(t) {
			return http.StatusBadRequest, "backup belongs to a previous database of the same name"
		}
		return 0, ""
	}
	rest := strings.TrimPrefix(key, project+"/")
	seg, _, ok := strings.Cut(rest, "/")
	if !ok || seg == "" {
		return http.StatusBadRequest, "key must live under an addon's prefix"
	}
	owner, _, err := h.ownedAddon(ctx, project, seg)
	if err != nil {
		if errors.Is(err, addons.ErrNotFound) {
			return http.StatusBadRequest, "backup belongs to an addon that no longer exists"
		}
		return http.StatusBadGateway, err.Error()
	}
	prefix := project + "/" + owner.Name + "/"
	if !strings.HasPrefix(key, prefix) {
		return http.StatusBadRequest, "key must live under the addon's own prefix"
	}
	if pitr.IsArchiveKey(prefix, key) {
		return http.StatusBadRequest, "that is part of the WAL archive, not a dump; use a point-in-time restore"
	}
	bucket := owner.BackupBucket(defBucket)
	t, err := backupKeyTime(ctx, cli, bucket, prefix, key)
	if err != nil {
		return http.StatusBadGateway, "stat backup: " + err.Error()
	}
	if !h.addonBackupOwnership(ctx, cli, bucket, prefix, owner).owns(t) {
		return http.StatusBadRequest, "backup belongs to a previous addon of the same name"
	}
	return 0, ""
}
