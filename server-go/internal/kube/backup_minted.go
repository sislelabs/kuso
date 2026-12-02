package kube

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Minted per-project backup credentials (ISO-2).
//
// Where the storage has an STS (AWS, MinIO), kuso asks it for a temporary
// key limited to the project's <project>/ prefix and writes it into the
// project's rendered Secret (ProjectBackupSecretName) in place of the
// bucket-wide key, with its session token. backupscope.Refresher renews
// it before it expires. A key an admin set by hand wins over a minted one.

const (
	// LabelBackupCredentialSource is "minted" on a rendered Secret that
	// holds a minted key.
	LabelBackupCredentialSource = "kuso.sislelabs.com/backup-credential-source"
	// AnnBackupCredentialIssued / AnnBackupCredentialExpires bound its
	// lifetime (RFC 3339).
	AnnBackupCredentialIssued  = "kuso.sislelabs.com/backup-credential-issued"
	AnnBackupCredentialExpires = "kuso.sislelabs.com/backup-credential-expires"
	// AnnBackupCredentialScope is what the key was minted for (settings and
	// buckets); a key for another scope is minted again.
	AnnBackupCredentialScope = "kuso.sislelabs.com/backup-credential-scope"
	// LabelS3SessionToken marks a pod template that passes the Secret's
	// sessionToken to its S3 clients. A minted key is useless to one that
	// doesn't, so a project is minted for only once all its readers do.
	LabelS3SessionToken = "kuso.sislelabs.com/s3-session-token"

	mintedSource = "minted"
)

// MintedBackupCredential is a project's minted key.
type MintedBackupCredential struct {
	AccessKeyID, SecretAccessKey, SessionToken string
	Issued, Expires                            time.Time
	Scope                                      string
}

// BackupSettings returns the instance backup Secret's data.
func (c *Client) BackupSettings(ctx context.Context) (map[string][]byte, error) {
	src, err := c.Clientset.CoreV1().Secrets(ServerSANamespace).Get(ctx, backupSecretName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, ErrBackupNotConfigured
	}
	if err != nil {
		return nil, fmt.Errorf("kube: read %s: %w", backupSecretName, err)
	}
	return src.Data, nil
}

// projectExecNamespace is where project's backup pods run.
func (c *Client) projectExecNamespace(ctx context.Context, project string) (string, error) {
	p, err := c.GetKusoProject(ctx, ServerSANamespace, project)
	if err == nil && p.Spec.Namespace != "" {
		return p.Spec.Namespace, nil
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return "", fmt.Errorf("kube: resolve namespace of %s: %w", project, err)
	}
	return ServerSANamespace, nil
}

// MintedBackupCredentialOf returns project's minted key, nil when its
// rendered Secret holds none.
func (c *Client) MintedBackupCredentialOf(ctx context.Context, project string) (*MintedBackupCredential, error) {
	ns, err := c.projectExecNamespace(ctx, project)
	if err != nil {
		return nil, err
	}
	sec, err := c.Clientset.CoreV1().Secrets(ns).Get(ctx, ProjectBackupSecretName(project), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("kube: read %s/%s: %w", ns, ProjectBackupSecretName(project), err)
	}
	return mintedOf(sec), nil
}

func mintedOf(sec *corev1.Secret) *MintedBackupCredential {
	if sec.Labels[LabelBackupCredentialSource] != mintedSource {
		return nil
	}
	issued, _ := time.Parse(time.RFC3339, sec.Annotations[AnnBackupCredentialIssued])
	expires, _ := time.Parse(time.RFC3339, sec.Annotations[AnnBackupCredentialExpires])
	return &MintedBackupCredential{
		AccessKeyID: string(sec.Data["accessKeyId"]), SecretAccessKey: string(sec.Data["secretAccessKey"]),
		SessionToken: string(sec.Data["sessionToken"]), Issued: issued, Expires: expires,
		Scope: sec.Annotations[AnnBackupCredentialScope],
	}
}

// WriteMintedBackupSecret renders project's Secret with the instance
// settings and cred.
func (c *Client) WriteMintedBackupSecret(ctx context.Context, project string, cred MintedBackupCredential) error {
	settings, err := c.BackupSettings(ctx)
	if err != nil {
		return err
	}
	data := make(map[string][]byte, len(settings)+1)
	for k, v := range settings {
		data[k] = v
	}
	data["accessKeyId"], data["secretAccessKey"], data["sessionToken"] = []byte(cred.AccessKeyID), []byte(cred.SecretAccessKey), []byte(cred.SessionToken)
	return c.writeProjectBackupSecret(ctx, project, data, map[string]string{LabelBackupCredentialSource: mintedSource}, map[string]string{
		AnnBackupCredentialIssued:  cred.Issued.UTC().Format(time.RFC3339),
		AnnBackupCredentialExpires: cred.Expires.UTC().Format(time.RFC3339),
		AnnBackupCredentialScope:   cred.Scope,
	})
}

// DropMintedBackupCredential puts the bucket-wide key back into project's
// Secret when it holds a minted one, so its backups keep running.
func (c *Client) DropMintedBackupCredential(ctx context.Context, project string) error {
	cur, err := c.MintedBackupCredentialOf(ctx, project)
	if err != nil || cur == nil {
		return err
	}
	return c.renderProjectBackupSecret(ctx, project, false)
}

// SyncBackupSecretCopy refreshes or drops ns's copy of the instance key,
// as the heal sweep does: it goes once every project there has its own.
func (c *Client) SyncBackupSecretCopy(ctx context.Context, ns string) error {
	return c.ensureBackupSecret(ctx, ns)
}

// BackupReadersTakeSessionToken reports whether every CronJob and WAL
// archiver of project in ns that reads a backup Secret passes its session
// token (LabelS3SessionToken), i.e. was rendered by a chart that does.
func (c *Client) BackupReadersTakeSessionToken(ctx context.Context, ns, project string) (bool, error) {
	names := []string{backupSecretName, ProjectBackupSecretName(project)}
	reads := func(spec *corev1.PodSpec) bool {
		for _, n := range names {
			if podSpecReadsSecret(spec, n) {
				return true
			}
		}
		return false
	}
	ours := func(m metav1.ObjectMeta, tmpl map[string]string) bool {
		p := m.Labels[LabelProject]
		if p == "" {
			p = tmpl[LabelProject]
		}
		return p == project || (p == "" && ns != ServerSANamespace)
	}
	cjs, err := c.Clientset.BatchV1().CronJobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, fmt.Errorf("kube: list cronjobs in %s: %w", ns, err)
	}
	for i := range cjs.Items {
		t := &cjs.Items[i].Spec.JobTemplate.Spec.Template
		if ours(cjs.Items[i].ObjectMeta, t.Labels) && reads(&t.Spec) && t.Labels[LabelS3SessionToken] != "true" {
			return false, nil
		}
	}
	deps, err := c.Clientset.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{LabelSelector: "kuso.sislelabs.com/role=wal-archiver"})
	if err != nil {
		return false, fmt.Errorf("kube: list archivers in %s: %w", ns, err)
	}
	for i := range deps.Items {
		t := &deps.Items[i].Spec.Template
		if ours(deps.Items[i].ObjectMeta, t.Labels) && reads(&t.Spec) && t.Labels[LabelS3SessionToken] != "true" {
			return false, nil
		}
	}
	return true, nil
}

// writeProjectBackupSecret creates or replaces project's rendered Secret.
func (c *Client) writeProjectBackupSecret(ctx context.Context, project string, data map[string][]byte, labels, annotations map[string]string) error {
	ns, err := c.projectExecNamespace(ctx, project)
	if err != nil {
		return err
	}
	l := map[string]string{ManagedByLabel: ManagedByValue, LabelBackupCredential: project, LabelProject: project}
	for k, v := range labels {
		l[k] = v
	}
	want := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: ProjectBackupSecretName(project), Namespace: ns, Labels: l, Annotations: annotations},
		Type:       corev1.SecretTypeOpaque,
		Data:       data,
	}
	secrets := c.Clientset.CoreV1().Secrets(ns)
	_, err = secrets.Create(ctx, want, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		_, err = secrets.Update(ctx, want, metav1.UpdateOptions{})
	}
	if err != nil {
		return fmt.Errorf("kube: write %s/%s: %w", ns, want.Name, err)
	}
	return nil
}
