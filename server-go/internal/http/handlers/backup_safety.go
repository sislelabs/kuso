package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/audit"
	"kuso/server/internal/backupscope"
	"kuso/server/internal/kube"
	"kuso/server/internal/registrybackup"
)

// backupInsecureHTTPKey in kuso-backup-s3 records that an admin accepted a
// plain-http endpoint (BLOB-7).
const backupInsecureHTTPKey = "allowInsecureHttp"

// checkBackupEndpointScheme refuses http:// unless allowed. SigV4 signs a
// request but does not encrypt it: every dump and the requests carrying
// it would cross the network in clear.
func checkBackupEndpointScheme(endpoint string, allow bool) (insecure bool, err error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return false, fmt.Errorf("invalid URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return false, nil
	}
	if !allow {
		return false, errors.New("plain http sends every backup unencrypted over the network; use https, or set allowInsecureHttp to accept that")
	}
	return true, nil
}

// BackupBucketSafety is what the backup health page shows about the
// bucket itself (BLOB-4, BLOB-7).
type BackupBucketSafety struct {
	Bucket           string `json:"bucket"`
	InsecureEndpoint bool   `json:"insecureEndpoint"`
	// Versioning: Enabled | Suspended | Off | unknown.
	Versioning string `json:"versioning"`
	// ObjectLock: Enabled | Off | unknown.
	ObjectLock string `json:"objectLock"`
	// ExpiryRule: On when a lifecycle rule deletes backups by age | Off |
	// unknown.
	ExpiryRule string `json:"expiryRule"`
	// ScopedProjects have their own prefix-limited key; every other
	// project's backup pods use the shared one.
	ScopedProjects []string `json:"scopedProjects"`
	Warnings       []string `json:"warnings,omitempty"`
}

type bucketStateReader interface {
	GetBucketVersioning(ctx context.Context, in *s3.GetBucketVersioningInput, opts ...func(*s3.Options)) (*s3.GetBucketVersioningOutput, error)
	GetObjectLockConfiguration(ctx context.Context, in *s3.GetObjectLockConfigurationInput, opts ...func(*s3.Options)) (*s3.GetObjectLockConfigurationOutput, error)
	GetBucketLifecycleConfiguration(ctx context.Context, in *s3.GetBucketLifecycleConfigurationInput, opts ...func(*s3.Options)) (*s3.GetBucketLifecycleConfigurationOutput, error)
}

// readBucketExpiry looks for lifecycle rules that delete objects by age.
// Snapshots of s3 addons and of the registry share what hasn't changed, so an
// old object is one the newest snapshot needs, and a point-in-time archive with
// a hole ends there. Many keys may not read the rules: that is no warning.
// roots are the folders kuso writes to.
func readBucketExpiry(ctx context.Context, cli bucketStateReader, bucket string, roots []string, out *BackupBucketSafety) {
	l, err := cli.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(bucket)})
	if err != nil {
		out.ExpiryRule = "unknown"
		if strings.Contains(err.Error(), "NoSuchLifecycleConfiguration") {
			out.ExpiryRule = "Off"
		}
		return
	}
	out.ExpiryRule = "Off"
	for _, r := range l.Rules {
		e := r.Expiration
		if r.Status != s3types.ExpirationStatusEnabled || e == nil || aws.ToInt32(e.Days) == 0 && e.Date == nil {
			continue
		}
		prefix := aws.ToString(r.Prefix) //nolint:staticcheck // older rules have it here
		if f := r.Filter; f != nil {
			// kuso puts no tags on what it stores.
			if f.Tag != nil || f.And != nil && len(f.And.Tags) > 0 {
				continue
			}
			prefix += aws.ToString(f.Prefix)
			if f.And != nil {
				prefix += aws.ToString(f.And.Prefix)
			}
		}
		if !slices.ContainsFunc(roots, func(root string) bool { return strings.HasPrefix(root, prefix) || strings.HasPrefix(prefix, root) }) {
			continue
		}
		out.ExpiryRule = "On"
		when := fmt.Sprintf("%d days after they were stored", aws.ToInt32(e.Days))
		if e.Date != nil {
			when = "on " + e.Date.UTC().Format("2006-01-02")
		}
		out.Warnings = append(out.Warnings, fmt.Sprintf("lifecycle rule %q on the bucket deletes backups %s. S3 addon and registry backups store an unchanged object once, so an old one may be what the newest backup needs. "+
			"Remove the rule, or let it expire only noncurrent versions: kuso deletes old backups itself", aws.ToString(r.ID), when))
	}
}

// readBucketProtection reports whether anything stops a credential holder
// from destroying dumps: versioning keeps overwritten/deleted objects,
// object lock makes them immutable. Read errors report "unknown".
func readBucketProtection(ctx context.Context, cli bucketStateReader, bucket string, out *BackupBucketSafety) {
	out.Versioning, out.ObjectLock = "unknown", "unknown"
	if v, err := cli.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(bucket)}); err != nil {
		out.Warnings = append(out.Warnings, "could not read bucket versioning: "+err.Error())
	} else if v.Status == "" {
		out.Versioning = "Off"
	} else {
		out.Versioning = string(v.Status)
	}
	l, err := cli.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: aws.String(bucket)})
	switch {
	case err != nil && strings.Contains(err.Error(), "ObjectLockConfigurationNotFound"):
		out.ObjectLock = "Off"
	case err != nil:
		out.Warnings = append(out.Warnings, "could not read object lock: "+err.Error())
	case l.ObjectLockConfiguration != nil && l.ObjectLockConfiguration.ObjectLockEnabled == s3types.ObjectLockEnabledEnabled:
		out.ObjectLock = "Enabled"
	default:
		out.ObjectLock = "Off"
	}
	if out.Versioning != string(s3types.BucketVersioningStatusEnabled) && out.ObjectLock != "Enabled" &&
		out.Versioning != "unknown" && out.ObjectLock != "unknown" {
		out.Warnings = append(out.Warnings, "nothing protects backups from deletion: anyone holding a backup key can delete every dump it can reach. "+
			"Enable bucket versioning (with a lifecycle rule expiring noncurrent versions) or object lock.")
	}
}

// computeBackupBucketSafety is nil when backups are not configured.
func computeBackupBucketSafety(ctx context.Context, kc *kube.Client, ns string) *BackupBucketSafety {
	if kc == nil || kc.Clientset == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sec, err := kc.Clientset.CoreV1().Secrets(ns).Get(ctx, backupSecretName, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	out := &BackupBucketSafety{Bucket: string(sec.Data["bucket"]), ScopedProjects: []string{}}
	if u, perr := url.Parse(string(sec.Data["endpoint"])); perr == nil && strings.EqualFold(u.Scheme, "http") {
		out.InsecureEndpoint = true
		out.Warnings = append(out.Warnings, "the backup endpoint is plain http: dumps travel unencrypted")
	}
	if scoped, serr := kc.ListScopedBackupCredentials(ctx); serr == nil {
		for _, s := range scoped {
			out.ScopedProjects = append(out.ScopedProjects, s.Project)
		}
	}
	roots := []string{registrybackup.Root, "kuso-"}
	if projects, perr := kc.ListKusoProjects(ctx, ns); perr == nil {
		var shared []string
		for i := range projects {
			p := projects[i].Name
			roots = append(roots, p+"/")
			if slices.Contains(out.ScopedProjects, p) {
				continue
			}
			if m, merr := kc.MintedBackupCredentialOf(ctx, p); merr == nil && m != nil && time.Now().Before(m.Expires) {
				out.ScopedProjects = append(out.ScopedProjects, p)
				continue
			}
			shared = append(shared, p)
		}
		slices.Sort(out.ScopedProjects)
		if len(shared) > 0 && !backupscope.Disabled() {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%d project(s) back up with the bucket-wide key, so each one's backup pods can read and delete every other project's dumps: %s. "+
				"kuso gives each project a key limited to its own prefix where the storage has an STS (AWS, MinIO), once its addons were re-rendered after an upgrade; "+
				"on other storage set one per project with `kuso backup settings project-key set <project>`.", len(shared), strings.Join(shared, ", ")))
		}
	}
	cli, err := newBackupS3Client(ctx, string(sec.Data["endpoint"]), string(sec.Data["region"]),
		string(sec.Data["accessKeyId"]), string(sec.Data["secretAccessKey"]))
	if err != nil {
		out.Versioning, out.ObjectLock, out.ExpiryRule = "unknown", "unknown", "unknown"
		out.Warnings = append(out.Warnings, "could not build an S3 client: "+err.Error())
		return out
	}
	readBucketProtection(ctx, cli, out.Bucket, out)
	readBucketExpiry(ctx, cli, out.Bucket, roots, out)
	return out
}

// backupBucketReachable checks that the instance backup key can reach
// bucket (BLOB-10). Nil when backups are not configured: there is nothing
// to write with yet.
func backupBucketReachable(ctx context.Context, kc *kube.Client, ns, bucket string) error {
	sec, err := kc.Clientset.CoreV1().Secrets(ns).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	cli, err := newBackupS3Client(ctx, string(sec.Data["endpoint"]), string(sec.Data["region"]),
		string(sec.Data["accessKeyId"]), string(sec.Data["secretAccessKey"]))
	if err != nil {
		return err
	}
	if _, err := cli.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)}); err != nil {
		return fmt.Errorf("the instance backup key cannot reach bucket %q: %w", bucket, err)
	}
	return nil
}

// ScopedBackupCredentialRequest is PUT /api/admin/backup-settings/projects/{project}.
type ScopedBackupCredentialRequest struct {
	AccessKeyID     string `json:"accessKeyId"`
	SecretAccessKey string `json:"secretAccessKey"`
}

func (h *BackupsHandler) requireProjectExists(ctx context.Context, w http.ResponseWriter, project string) bool {
	if _, err := h.Kube.GetKusoProject(ctx, h.Namespace, project); err != nil {
		if apierrors.IsNotFound(err) {
			writeErr(w, http.StatusNotFound, "project "+project+" not found")
		} else {
			writeErr(w, http.StatusBadGateway, err.Error())
		}
		return false
	}
	return true
}

// ListScopedCredentials is GET /api/admin/backup-settings/projects.
func (h *BackupsHandler) ListScopedCredentials(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := backupCtx(r)
	defer cancel()
	out, err := h.Kube.ListScopedBackupCredentials(ctx)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if out == nil {
		out = []kube.ScopedBackupCredential{}
	}
	writeJSON(w, http.StatusOK, out)
}

// ScopedCredentialPolicy is GET /api/admin/backup-settings/projects/{project}/policy.
func (h *BackupsHandler) ScopedCredentialPolicy(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	project := chi.URLParam(r, "project")
	ctx, cancel := backupCtx(r)
	defer cancel()
	if !h.requireProjectExists(ctx, w, project) {
		return
	}
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if err != nil {
		writeErr(w, http.StatusPreconditionFailed, "backups not configured: set backup settings first")
		return
	}
	writeJSON(w, http.StatusOK, backupscope.Policy([]string{string(sec.Data["bucket"])}, project))
}

// PutScopedCredential is PUT /api/admin/backup-settings/projects/{project}.
// The key is verified against the bucket before it is stored.
func (h *BackupsHandler) PutScopedCredential(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	project := chi.URLParam(r, "project")
	var req ScopedBackupCredentialRequest
	if err := decodeStrict(r.Body, &req); err != nil || req.AccessKeyID == "" || req.SecretAccessKey == "" {
		writeErr(w, http.StatusBadRequest, badBody(err, "accessKeyId and secretAccessKey required"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	if !h.requireProjectExists(ctx, w, project) {
		return
	}
	sec, err := h.Kube.Clientset.CoreV1().Secrets(h.Namespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if err != nil {
		writeErr(w, http.StatusPreconditionFailed, "backups not configured: set backup settings first")
		return
	}
	cli, err := newBackupS3Client(ctx, string(sec.Data["endpoint"]), string(sec.Data["region"]), req.AccessKeyID, req.SecretAccessKey)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := backupscope.Verify(ctx, cli, string(sec.Data["bucket"]), project); err != nil {
		writeErr(w, http.StatusBadRequest, "key rejected: "+err.Error())
		return
	}
	if err := h.Kube.SetScopedBackupCredential(ctx, project, req.AccessKeyID, req.SecretAccessKey); err != nil {
		h.Logger.Error("backup: store scoped credential", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: auditUser(ctx), Severity: "critical", Action: "backup.scoped_credential",
		Pipeline: project, Resource: kube.BackupScopedSecretName,
		Message: "project backup key set to " + req.AccessKeyID,
	})
	writeJSON(w, http.StatusOK, map[string]string{
		"secret":  kube.ProjectBackupSecretName(project),
		"message": "the project's backup CronJobs switch to this key on their next reconcile (within 30 minutes)",
	})
}

// DeleteScopedCredential is DELETE /api/admin/backup-settings/projects/{project}:
// the project goes back to the shared key.
func (h *BackupsHandler) DeleteScopedCredential(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	project := chi.URLParam(r, "project")
	ctx, cancel := backupCtx(r)
	defer cancel()
	if err := h.Kube.SetScopedBackupCredential(ctx, project, "", ""); err != nil && !errors.Is(err, kube.ErrBackupNotConfigured) {
		h.Logger.Error("backup: drop scoped credential", "project", project, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	h.Audit.Log(ctx, audit.Entry{
		User: auditUser(ctx), Severity: "critical", Action: "backup.scoped_credential",
		Pipeline: project, Resource: kube.BackupScopedSecretName,
		Message: "project backup key removed; back to the shared key",
	})
	w.WriteHeader(http.StatusNoContent)
}
