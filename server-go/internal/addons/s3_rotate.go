package addons

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"strconv"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// S3 credential rotation (BLOB-2). The kusoaddon chart never rotates a
// key on its own: it reads every credential back from its Secret. This
// is the explicit path, and the only way an addon created before scoped
// credentials moves its apps off the MinIO root key.
//
// Rotation is two-phase so no running app loses access mid-flight:
//  1. RotateS3Credentials creates a new app user in MinIO (no admin rights) (a
//     Job using the root Secret), and only once it exists writes the new
//     key into <addon>-conn, remembering the old key in an annotation.
//     Apps pick the new key up on their next restart.
//  2. RevokePreviousS3Credentials, run after those restarts, removes the
//     old user. It refuses to touch the root user.
//
// MinIO root cannot be revoked through its API, only replaced: with
// RotateRoot the root Secret gets a new password and MinIO restarts to
// read it (BLOB-3), so a root key that leaked while apps held it stops
// working. Nothing else reads root except the chart's init Job, the
// backup CronJob and these admin Jobs, which all read the Secret at start.

const (
	annS3PreviousKey = "kuso.sislelabs.com/s3-previous-access-key"
	s3RootSuffix     = "-root"
	s3ReadOnlySuffix = "-readonly"
	s3RoleLabel      = "kuso.sislelabs.com/role"
	// s3RWPolicy must match the chart's (kusoaddon/templates/s3.yaml). A MinIO
	// serves one addon, so the app key reaches every bucket on it, including
	// ones the app creates, but none of MinIO's admin API.
	s3RWPolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":["s3:ListAllMyBuckets","s3:CreateBucket","s3:GetBucketLocation","s3:ListBucket","s3:ListBucketMultipartUploads","s3:ListBucketVersions"],"Resource":["arn:aws:s3:::*"]},{"Effect":"Allow","Action":["s3:GetObject","s3:GetObjectVersion","s3:GetObjectTagging","s3:PutObject","s3:PutObjectTagging","s3:DeleteObject","s3:DeleteObjectVersion","s3:AbortMultipartUpload","s3:ListMultipartUploadParts"],"Resource":["arn:aws:s3:::*/*"]}]}`
)

// s3AdminImage gets the MinIO root credentials. Same image as the chart's
// init Job; both pinned by hack/release.sh.
const s3AdminImage = "pgsty/mc:RELEASE.2026-12-26T00-00-00Z@sha256:20164e69395ae07edfb81e9a5160cda33e36e86cdfabba6f11b7c3b8e5b5c8af"

// s3AdminJobTimeout bounds how long the API waits for the MinIO admin Job.
var s3AdminJobTimeout = 2 * time.Minute

// s3AdminPoll is the Job status poll interval (tests shorten it).
var s3AdminPoll = 2 * time.Second

// S3RotateResult is what a rotation reports back.
type S3RotateResult struct {
	AccessKeyID         string `json:"accessKeyId"`
	PreviousAccessKeyID string `json:"previousAccessKeyId,omitempty"`
	// PreviousWasRoot: the addon predates scoped credentials; the old key
	// is MinIO root, which stays (it is not revocable) but no app holds
	// it any more once they restart.
	PreviousWasRoot bool `json:"previousWasRoot"`
	// RootRotated: MinIO now runs with a new root password; the old one
	// is dead.
	RootRotated bool   `json:"rootRotated"`
	Message     string `json:"message"`
}

// S3RotateOptions tunes a rotation.
type S3RotateOptions struct {
	// RotateRoot also replaces the MinIO root password (one restart).
	RotateRoot bool `json:"rotateRoot,omitempty"`
}

// annS3RootRotatedAt on the MinIO pod template forces the restart that
// makes MinIO read a rotated root password.
const annS3RootRotatedAt = "kuso.sislelabs.com/s3-root-rotated-at"

func randString(n int) (string, error) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, n)
	for i := range b {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
		if err != nil {
			return "", err
		}
		b[i] = alphabet[v.Int64()]
	}
	return string(b), nil
}

func (s *Service) ownedS3Addon(ctx context.Context, project, name string) (*kube.KusoAddon, string, error) {
	a, err := s.GetOwned(ctx, project, name)
	if err != nil {
		return nil, "", err
	}
	if a.Spec.Kind != "s3" || a.Spec.External != nil || a.Spec.UseInstanceAddon != "" {
		return nil, "", fmt.Errorf("%w: credential rotation applies to in-cluster s3 addons only", ErrInvalid)
	}
	return a, s.nsFor(ctx, project), nil
}

// RotateS3Credentials mints a new app user and swaps it
// into the addon's conn Secret. See the file comment.
func (s *Service) RotateS3Credentials(ctx context.Context, project, name string, opts S3RotateOptions) (*S3RotateResult, error) {
	return s.rotateS3Credentials(ctx, project, name, opts, false)
}

func (s *Service) rotateS3Credentials(ctx context.Context, project, name string, opts S3RotateOptions, resumeOnly bool) (*S3RotateResult, error) {
	a, ns, err := s.ownedS3Addon(ctx, project, name)
	if err != nil {
		return nil, err
	}
	ctx, cancel := detachedChange(ctx, s3ChangeBudget)
	defer cancel()
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	root, err := secrets.Get(ctx, a.Name+s3RootSuffix, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("%w: %s has no root Secret; put it back first with: kuso project addon repair-password %s %s", ErrConflict, a.Name, project, ShortName(project, a.Name))
	}
	if err != nil {
		return nil, fmt.Errorf("read root secret: %w", err)
	}
	connName := connSecretName(a.Name)
	ch, err := s.beginCredentialChange(ctx, ns, a.Name, credentialKindS3, a, s3ChangeBudget, func() (map[string][]byte, error) {
		if resumeOnly {
			return nil, errNothingToResume
		}
		conn, err := secrets.Get(ctx, connName, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: %s is missing; put it back first with: kuso project addon repair-password %s %s", ErrConflict, connName, project, ShortName(project, a.Name))
		}
		if err != nil {
			return nil, fmt.Errorf("read conn secret: %w", err)
		}
		if prev := conn.Annotations[annS3PreviousKey]; prev != "" {
			return nil, fmt.Errorf("%w: the previous key %s is not revoked yet; restart the services using %s, then revoke it first", ErrConflict, prev, connName)
		}
		if len(conn.Data["S3_ACCESS_KEY_ID"]) == 0 || len(conn.Data["S3_BUCKET"]) == 0 {
			return nil, fmt.Errorf("%w: conn secret %s lacks S3_ACCESS_KEY_ID/S3_BUCKET", ErrInvalid, connName)
		}
		newKey, err := randString(20)
		if err != nil {
			return nil, err
		}
		newSecret, err := randString(40)
		if err != nil {
			return nil, err
		}
		data := map[string][]byte{credKeyAccessKey: []byte(newKey), credKeyNew: []byte(newSecret), credKeyOldKey: conn.Data["S3_ACCESS_KEY_ID"]}
		if opts.RotateRoot {
			data[credKeyRotateRoot] = []byte("true")
		}
		return data, nil
	})
	if err != nil {
		return nil, err
	}
	opts.RotateRoot = opts.RotateRoot || ch.get(credKeyRotateRoot) == "true"
	newKey, oldKey := ch.get(credKeyAccessKey), ch.get(credKeyOldKey)
	wasRoot := oldKey == string(root.Data["MINIO_ROOT_USER"])
	if err := s.swapS3AppKey(ctx, ch, ns, a, root, wasRoot); err != nil {
		return nil, err
	}

	res := &S3RotateResult{AccessKeyID: newKey, PreviousWasRoot: wasRoot}
	if wasRoot {
		res.Message = "conn Secret now holds an app key without admin rights instead of MinIO root. MinIO restarts once to read root from " + root.Name + ". Restart the services that use " + connName + "."
	} else {
		res.PreviousAccessKeyID = oldKey
		res.Message = "restart the services that use " + connName + ", then revoke the previous key"
	}
	if opts.RotateRoot {
		if err := s.rotateS3RootPassword(ctx, ch, ns, a, root.Name); err != nil {
			return nil, fmt.Errorf("the app key was rotated (%s now holds %s) but the root password was not: %w", connName, newKey, err)
		}
		res.RootRotated = true
		res.Message += " The MinIO root password was replaced and MinIO restarted: anything still using the old root key"
		if wasRoot {
			res.Message += " (on this addon, every service not yet restarted)"
		}
		res.Message += " is now refused."
	}
	ch.finish(ctx)
	if err := s.nudgeAddon(ctx, ns, a.Name); err != nil {
		slog.WarnContext(ctx, "addons: the release still holds the previous key until its next reconcile", "addon", a.Name, "err", err)
	}
	return res, nil
}

// swapS3AppKey creates the recorded app user in MinIO and writes it into the
// conn Secret. Until that write nothing uses the new user, so an error before
// it drops the change.
func (s *Service) swapS3AppKey(ctx context.Context, ch *credentialChange, ns string, a *kube.KusoAddon, root *corev1.Secret, wasRoot bool) error {
	connName := connSecretName(a.Name)
	newKey, oldKey := ch.get(credKeyAccessKey), ch.get(credKeyOldKey)
	conn, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connName, metav1.GetOptions{})
	if err != nil {
		ch.release(ctx)
		return fmt.Errorf("read conn secret: %w", err)
	}
	switch string(conn.Data["S3_ACCESS_KEY_ID"]) {
	case newKey:
		return nil
	case oldKey:
	default:
		ch.finish(ctx)
		return fmt.Errorf("%w: %s was rewritten while a rotation was unfinished; rotate again", ErrConflict, connName)
	}
	if wasRoot {
		// A pre-scoping MinIO reads its root from the conn Secret, which is
		// about to hold the app user. Re-point it at the root Secret first
		// (what the chart renders once the addon is no longer legacy), so a
		// MinIO restart between the swap and the next reconcile can never
		// boot with the app key as root. The root Secret was seeded from
		// these same values; refuse if they have since diverged.
		if string(root.Data["MINIO_ROOT_PASSWORD"]) != string(conn.Data["S3_SECRET_ACCESS_KEY"]) {
			ch.finish(ctx)
			return fmt.Errorf("%w: %s and %s disagree on the root password; not rotating", ErrConflict, root.Name, connName)
		}
		if err := s.pointMinIOAtRootSecret(ctx, ns, a.Name, root.Name); err != nil {
			ch.finish(ctx)
			return err
		}
	}
	env := []corev1.EnvVar{
		{Name: "MINIO_HOST", Value: a.Name},
		{Name: "BUCKET", Value: string(conn.Data["S3_BUCKET"])},
		{Name: "RW_POLICY_JSON", Value: s3RWPolicy},
	}
	if err := s.runS3AdminJob(ctx, ns, a, "rotate", s3RotateScript, root.Name, env, map[string][]byte{
		"NEW_KEY": []byte(newKey), "NEW_SECRET": []byte(ch.get(credKeyNew)),
	}); err != nil {
		ch.finish(ctx)
		return err
	}
	err = s.updateConnSecret(ctx, ns, connName, func(sec *corev1.Secret) (bool, error) {
		switch string(sec.Data["S3_ACCESS_KEY_ID"]) {
		case newKey:
			return false, nil
		case oldKey:
		default:
			return false, fmt.Errorf("%w: %s changed while its key was rotated", ErrConflict, connName)
		}
		for _, k := range []string{"S3_ACCESS_KEY_ID", "AWS_ACCESS_KEY_ID"} {
			sec.Data[k] = []byte(newKey)
		}
		for _, k := range []string{"S3_SECRET_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY"} {
			sec.Data[k] = []byte(ch.get(credKeyNew))
		}
		if !wasRoot {
			metav1.SetMetaDataAnnotation(&sec.ObjectMeta, annS3PreviousKey, oldKey)
		}
		return true, nil
	})
	if err != nil {
		ch.release(ctx)
		return fmt.Errorf("write rotated conn secret (the new MinIO user exists but is unused; kuso retries on its own): %w", err)
	}
	return nil
}

// rotateS3RootPassword writes a new root password into the root Secret,
// restarts MinIO onto it, and proves the new password works. The password is
// recorded first: a server lost before the restart leaves a Secret the
// running MinIO doesn't know, and the resumed change restarts it.
func (s *Service) rotateS3RootPassword(ctx context.Context, ch *credentialChange, ns string, a *kube.KusoAddon, rootName string) error {
	if ch.get(credKeyRoot) == "" {
		newPass, err := randString(40)
		if err != nil {
			return err
		}
		if err := ch.save(ctx, credKeyRoot, newPass); err != nil {
			ch.release(ctx)
			return err
		}
	}
	newPass := ch.get(credKeyRoot)
	var oldPass []byte
	if err := s.updateConnSecret(ctx, ns, rootName, func(sec *corev1.Secret) (bool, error) {
		if string(sec.Data["MINIO_ROOT_PASSWORD"]) == newPass {
			return false, nil
		}
		oldPass = append([]byte(nil), sec.Data["MINIO_ROOT_PASSWORD"]...)
		sec.Data["MINIO_ROOT_PASSWORD"] = []byte(newPass)
		return true, nil
	}); err != nil {
		ch.release(ctx)
		return fmt.Errorf("write new root password: %w", err)
	}
	if err := s.restartMinIOOnRootSecret(ctx, ns, a.Name, rootName); err != nil {
		if len(oldPass) == 0 {
			ch.release(ctx)
			return err
		}
		if rerr := s.updateConnSecret(ctx, ns, rootName, func(sec *corev1.Secret) (bool, error) {
			sec.Data["MINIO_ROOT_PASSWORD"] = oldPass
			return true, nil
		}); rerr != nil {
			ch.release(ctx)
			return fmt.Errorf("%w; putting the old root password back into %s also failed (%v): restart MinIO by hand so it reads the new one", err, rootName, rerr)
		}
		ch.finish(ctx)
		return err
	}
	if err := s.runS3AdminJob(ctx, ns, a, "rootcheck", s3RootCheckScript, rootName, []corev1.EnvVar{{Name: "MINIO_HOST", Value: a.Name}}, nil); err != nil {
		ch.finish(ctx)
		return fmt.Errorf("MinIO was restarted onto the new root password in %s but has not confirmed it (it may still be starting; check its pod): %w", rootName, err)
	}
	return nil
}

// restartMinIOOnRootSecret points MinIO's root env at the root Secret and
// stamps the pod template so the single pod restarts and re-reads it.
func (s *Service) restartMinIOOnRootSecret(ctx context.Context, ns, sts, rootSecret string) error {
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{annS3RootRotatedAt: time.Now().UTC().Format(time.RFC3339)}},
		"spec":     minIORootEnvPatch(rootSecret),
	}}})
	if _, err := s.Kube.Clientset.AppsV1().StatefulSets(ns).Patch(ctx, sts, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("restart MinIO: %w", err)
	}
	return nil
}

func minIORootEnvPatch(rootSecret string) map[string]any {
	ref := func(key string) map[string]any {
		return map[string]any{"name": key, "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": rootSecret, "key": key}}}
	}
	return map[string]any{"containers": []any{map[string]any{"name": "minio", "env": []any{ref("MINIO_ROOT_USER"), ref("MINIO_ROOT_PASSWORD")}}}}
}

// RevokePreviousS3Credentials removes the app user a rotation replaced.
func (s *Service) RevokePreviousS3Credentials(ctx context.Context, project, name string) (string, error) {
	a, ns, err := s.ownedS3Addon(ctx, project, name)
	if err != nil {
		return "", err
	}
	ctx, cancel := detachedChange(ctx, s3ChangeBudget)
	defer cancel()
	// Backup, restore and copy Jobs may still hold the previous key.
	ctx, done, err := s.beginOp(ctx, ns, a.Name, addonop.Rotate, s3ChangeBudget+credentialLeaseSlack)
	if err != nil {
		return "", err
	}
	defer done()
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	conn, err := secrets.Get(ctx, connSecretName(a.Name), metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read conn secret: %w", err)
	}
	prev := conn.Annotations[annS3PreviousKey]
	if prev == "" {
		return "", fmt.Errorf("%w: no previous key to revoke", ErrNotFound)
	}
	root, err := secrets.Get(ctx, a.Name+s3RootSuffix, metav1.GetOptions{})
	if err != nil {
		return "", fmt.Errorf("read root secret: %w", err)
	}
	if prev == string(root.Data["MINIO_ROOT_USER"]) || prev == string(conn.Data["S3_ACCESS_KEY_ID"]) {
		return "", fmt.Errorf("%w: refusing to remove the root or current key", ErrInvalid)
	}
	script := `set -eu
i=0; until mc alias set local "http://${MINIO_HOST}:9000" "${ROOT_USER}" "${ROOT_PASSWORD}" >/dev/null 2>&1; do i=$((i+1)); [ "$i" -ge 30 ] && { echo "MinIO unreachable" >&2; exit 1; }; sleep 2; done
if mc admin user info local "${OLD_KEY}" >/dev/null 2>&1; then
  mc admin user remove local "${OLD_KEY}"
fi
echo "==> previous app user removed"
`
	if err := s.runS3AdminJob(ctx, ns, a, "revoke", script, root.Name, []corev1.EnvVar{{Name: "MINIO_HOST", Value: a.Name}},
		map[string][]byte{"OLD_KEY": []byte(prev)}); err != nil {
		return "", err
	}
	if err := s.updateConnSecret(ctx, ns, conn.Name, func(sec *corev1.Secret) (bool, error) {
		if sec.Annotations[annS3PreviousKey] != prev {
			return false, nil
		}
		delete(sec.Annotations, annS3PreviousKey)
		return true, nil
	}); err != nil {
		return "", fmt.Errorf("clear previous-key annotation: %w", err)
	}
	return prev, nil
}

// s3AdminJobName is "<addon>-s3-<verb>-<ts>", shortened to a valid
// 63-char name by keeping a prefix of the addon name plus a hash of the
// full one, so it never starts with '-' and stays unique per addon.
func s3AdminJobName(addon, verb string, now time.Time) string {
	suffix := "-s3-" + verb + "-" + strconv.FormatInt(now.Unix(), 36)
	name := addon + suffix
	if len(name) <= 63 {
		return name
	}
	sum := sha256.Sum256([]byte(addon))
	h := "-" + hex.EncodeToString(sum[:])[:8]
	keep := 63 - len(suffix) - len(h)
	if keep < 1 {
		keep = 1
	}
	return strings.TrimRight(addon[:keep], "-.") + h + suffix
}

// pointMinIOAtRootSecret patches the MinIO StatefulSet's root env to
// read from the root Secret (a rolling restart of the single pod).
func (s *Service) pointMinIOAtRootSecret(ctx context.Context, ns, sts, rootSecret string) error {
	patch, _ := json.Marshal(map[string]any{"spec": map[string]any{"template": map[string]any{"spec": minIORootEnvPatch(rootSecret)}}})
	if _, err := s.Kube.Clientset.AppsV1().StatefulSets(ns).Patch(ctx, sts, types.StrategicMergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("point MinIO at %s: %w", rootSecret, err)
	}
	return nil
}

// runS3AdminJob runs script with mc against the addon's MinIO as root and
// waits for it. Credentials travel in a Secret the Job owns, never in the
// Job spec.
func (s *Service) runS3AdminJob(ctx context.Context, ns string, a *kube.KusoAddon, verb, script, rootSecret string, env []corev1.EnvVar, creds map[string][]byte) error {
	name := s3AdminJobName(a.Name, verb, time.Now())
	labels := map[string]string{
		kube.LabelProject:              a.Spec.Project,
		"kuso.sislelabs.com/addon":     a.Name,
		"kuso.sislelabs.com/role":      "s3-admin",
		"app.kubernetes.io/managed-by": "kuso",
	}
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	secretRef := func(n, sec, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: n, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: sec}, Key: key}}}
	}
	env = append(env,
		secretRef("ROOT_USER", rootSecret, "MINIO_ROOT_USER"),
		secretRef("ROOT_PASSWORD", rootSecret, "MINIO_ROOT_PASSWORD"),
		corev1.EnvVar{Name: "HOME", Value: "/tmp"},
	)
	for k := range creds {
		env = append(env, secretRef(k, name, k))
	}
	uid := int64(1001)
	ttl := int32(600)
	backoff := int32(2)
	f := false
	t := true
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &t, RunAsUser: &uid, RunAsGroup: &uid, FSGroup: &uid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{{
						Name:    "mc",
						Image:   s3AdminImage,
						Command: []string{"sh", "-c", script},
						Env:     env,
						SecurityContext: &corev1.SecurityContext{
							AllowPrivilegeEscalation: &f,
							Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
						},
						VolumeMounts: []corev1.VolumeMount{{Name: "home", MountPath: "/tmp"}},
					}},
					Volumes: []corev1.Volume{{Name: "home", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}},
				},
			},
		},
	}
	// Job first, then the creds Secret born owned by it, so TTL/GC always
	// reaps the Secret. The pod waits in CreateContainerConfigError for the
	// moments until the Secret exists; the kubelet retries on its own.
	created, err := s.Kube.Clientset.BatchV1().Jobs(ns).Create(ctx, job, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("create admin job: %w", err)
	}
	owner := metav1.OwnerReference{APIVersion: "batch/v1", Kind: "Job", Name: created.Name, UID: created.UID}
	if _, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels, OwnerReferences: []metav1.OwnerReference{owner}},
		Data:       creds,
	}, metav1.CreateOptions{}); err != nil {
		bg := metav1.DeletePropagationBackground
		_ = s.Kube.Clientset.BatchV1().Jobs(ns).Delete(ctx, name, metav1.DeleteOptions{PropagationPolicy: &bg})
		return fmt.Errorf("create admin job secret: %w", err)
	}

	deadline := time.Now().Add(s3AdminJobTimeout)
	for {
		j, err := s.Kube.Clientset.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("watch admin job %s: %w", name, err)
		}
		for _, c := range j.Status.Conditions {
			if c.Status != corev1.ConditionTrue {
				continue
			}
			switch c.Type {
			case batchv1.JobComplete:
				return nil
			case batchv1.JobFailed:
				return fmt.Errorf("MinIO admin job %s failed (see its pod logs); nothing was changed in %s", name, connSecretName(a.Name))
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("MinIO admin job %s did not finish in %s; nothing was changed in %s", name, s3AdminJobTimeout, connSecretName(a.Name))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(s3AdminPoll):
		}
	}
}

// s3RootCheckScript waits out the MinIO restart and proves the root
// Secret's password is the one MinIO now runs with.
const s3RootCheckScript = `set -eu
i=0; until mc alias set local "http://${MINIO_HOST}:9000" "${ROOT_USER}" "${ROOT_PASSWORD}" >/dev/null 2>&1; do i=$((i+1)); [ "$i" -ge 50 ] && { echo "MinIO does not accept the new root password" >&2; exit 1; }; sleep 2; done
mc admin info local >/dev/null
echo "==> MinIO runs with the new root password"
`

// s3RotateScript runs in s3AdminImage, which ships no grep/awk/sed.
const s3RotateScript = `set -eu
i=0; until mc alias set local "http://${MINIO_HOST}:9000" "${ROOT_USER}" "${ROOT_PASSWORD}" >/dev/null 2>&1; do i=$((i+1)); [ "$i" -ge 30 ] && { echo "MinIO unreachable" >&2; exit 1; }; sleep 2; done
printf '%s\n' "${RW_POLICY_JSON}" > /tmp/rw.json
mc admin policy create local "kuso-rw-${BUCKET}" /tmp/rw.json >/dev/null
mc admin user add local "${NEW_KEY}" "${NEW_SECRET}" >/dev/null
mc admin policy attach local "kuso-rw-${BUCKET}" --user "${NEW_KEY}" >/dev/null 2>&1 || true
# pgsty/mc ships no grep/awk/sed: match with the shell.
info=$(mc admin user info local "${NEW_KEY}")
case "$info" in *"kuso-rw-${BUCKET}"*) ;; *) echo "policy kuso-rw-${BUCKET} not attached to the new user" >&2; exit 1 ;; esac
echo "==> new app user ready"
`
