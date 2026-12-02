package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// A plain delete keeps a native addon's data volumes and its Secrets. This
// file brings such an addon back: the same CR over the same volume.

// ErrNeedsAdmin: kuso can't prove the kept data belongs to this project as
// it is now, so only an instance admin may bring it back.
var ErrNeedsAdmin = errors.New("instance admin required")

// retainedSpecAnnotation, on a deleted addon's kept conn Secret, records
// what is needed to run its data again.
const retainedSpecAnnotation = "kuso.sislelabs.com/retained-spec"

type retainedRecord struct {
	Spec kube.KusoAddonSpec `json:"spec"`
	// ProjectUID of the project that owned the addon. A deleted and
	// re-created project of the same name has another one.
	ProjectUID string `json:"projectUID,omitempty"`
	DeletedAt  string `json:"deletedAt"`
	// BackupOwner is kube.BackupOwner of the deleted addon.
	BackupOwner string `json:"backupOwner,omitempty"`
}

// backupOwner is the annotation that carries a deleted addon's backups over
// to its replacement: nil unless both belong to the same project.
func (r *retainedRecord) backupOwner(projectUID string) map[string]string {
	if r == nil || r.BackupOwner == "" || projectUID == "" || r.ProjectUID != projectUID {
		return nil
	}
	return map[string]string{kube.AnnotationBackupOwner: r.BackupOwner}
}

// RetainedAddon is a deleted addon whose data volumes are still there.
type RetainedAddon struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Version   string   `json:"version,omitempty"`
	DeletedAt string   `json:"deletedAt,omitempty"`
	Volumes   []string `json:"volumes"`
	// NeedsAdmin: only an instance admin can bring it back.
	NeedsAdmin bool `json:"needsAdmin"`
	// NeedsVersion: deleted before kuso recorded the engine version, so it
	// must be given.
	NeedsVersion bool `json:"needsVersion"`
	// NeedsKind: its connection Secret is gone, so the kind must be given
	// too. A password only that Secret held may be lost for good.
	NeedsKind bool `json:"needsKind,omitempty"`
}

// ReattachRequest brings a deleted addon back. Kind, Version and Database
// are only needed when its settings weren't recorded at delete time.
type ReattachRequest struct {
	Kind     string
	Version  string
	Database string
	// Admin: the caller is an instance admin.
	Admin bool
}

// recordRetained notes the spec of an addon about to be deleted with its
// data kept. Best-effort: without it a reattach needs the settings by hand.
func (s *Service) recordRetained(ctx context.Context, ns, project string, cr *kube.KusoAddon) {
	if s.Kube.Clientset == nil || cr.Spec.External != nil || cr.Labels[kube.LabelEnv] != "" {
		return
	}
	rec := retainedRecord{Spec: cr.Spec, DeletedAt: time.Now().UTC().Format(time.RFC3339), BackupOwner: kube.BackupOwnerOf(cr).Annotation()}
	if p, err := s.Kube.GetKusoProject(ctx, s.Namespace, project); err == nil {
		rec.ProjectUID = string(p.UID)
	}
	if err := s.annotateConn(ctx, ns, cr.Name, &rec); err != nil && !apierrors.IsNotFound(err) {
		slog.Default().Warn("addon delete: settings not recorded for a later reattach", "addon", cr.Name, "err", err)
	}
}

// carryTenantBackups: an instance database that outlived its addon is this
// one's again, and so are its dumps.
func (s *Service) carryTenantBackups(ctx context.Context, ns, projectUID string, addon *kube.KusoAddon, kept bool) {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecretName(addon.Name), metav1.GetOptions{})
	if err != nil {
		slog.Default().Warn("instance addon: older backups not carried over; an instance admin can adopt them", "addon", addon.Name, "err", err)
		return
	}
	rec := readRecord(sec)
	if rec == nil {
		return
	}
	if kept && rec.Spec.UseInstanceAddon == addon.Spec.UseInstanceAddon {
		for k, v := range rec.backupOwner(projectUID) {
			metav1.SetMetaDataAnnotation(&addon.ObjectMeta, k, v)
		}
	}
	if err := s.annotateConn(ctx, ns, addon.Name, nil); err != nil {
		slog.Default().Warn("instance addon: clear the recorded settings", "addon", addon.Name, "err", err)
	}
}

func (s *Service) annotateConn(ctx context.Context, ns, fqn string, rec *retainedRecord) error {
	var val any
	if rec != nil {
		raw, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		val = string(raw)
	}
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]any{retainedSpecAnnotation: val}}})
	if err != nil {
		return err
	}
	_, err = s.Kube.Clientset.CoreV1().Secrets(ns).Patch(ctx, connSecretName(fqn), types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

func readRecord(sec *corev1.Secret) *retainedRecord {
	var rec retainedRecord
	if raw := sec.Annotations[retainedSpecAnnotation]; raw == "" || json.Unmarshal([]byte(raw), &rec) != nil || rec.Spec.Kind == "" {
		return nil
	}
	return &rec
}

// projectUID is "" when the project carries none (tests).
func (s *Service) projectUID(ctx context.Context, project string) (string, error) {
	p, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if apierrors.IsNotFound(err) {
		return "", fmt.Errorf("%w: project %s", ErrNotFound, project)
	}
	if err != nil {
		return "", fmt.Errorf("read project: %w", err)
	}
	return string(p.UID), nil
}

// ListRetained lists the project's deleted addons whose data was kept.
func (s *Service) ListRetained(ctx context.Context, project string) ([]RetainedAddon, error) {
	out := []RetainedAddon{}
	if s.Kube == nil || s.Kube.Clientset == nil {
		return out, nil
	}
	uid, err := s.projectUID(ctx, project)
	if err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	secs, err := s.Kube.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{
		LabelSelector: "app.kubernetes.io/name=kusoaddon," + kube.LabelProject + "=" + project,
	})
	if err != nil {
		return nil, fmt.Errorf("list kept connection secrets: %w", err)
	}
	have := map[string]bool{}
	if err := s.Kube.EachCR(ctx, kube.GVRAddons, ns, func(a *unstructured.Unstructured) {
		// One on its way out is already kept data, not a live addon.
		if a.GetDeletionTimestamp() == nil {
			have[a.GetName()] = true
		}
	}); err != nil {
		return nil, err
	}
	for i := range secs.Items {
		sec := &secs.Items[i]
		fqn := sec.Labels["app.kubernetes.io/instance"]
		if fqn == "" || have[fqn] || sec.Name != connSecretName(fqn) {
			continue
		}
		pvcs, err := s.retainedPVCsForAddon(ctx, ns, fqn)
		if err != nil {
			return nil, err
		}
		if len(pvcs) == 0 {
			continue
		}
		r := RetainedAddon{Name: ShortName(project, fqn), Kind: sec.Labels["kuso.sislelabs.com/addon-kind"], Volumes: pvcs, NeedsAdmin: true, NeedsVersion: true}
		if rec := readRecord(sec); rec != nil {
			r.Kind, r.Version, r.DeletedAt, r.NeedsVersion = rec.Spec.Kind, rec.Spec.Version, rec.DeletedAt, false
			r.NeedsAdmin = rec.ProjectUID != uid
		}
		out = append(out, r)
		have[fqn] = true
	}
	lost, err := s.retainedWithoutSecret(ctx, ns, project, have)
	if err != nil {
		return nil, err
	}
	out = append(out, lost...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// retainedWithoutSecret lists the project's kept volumes that no addon and
// no connection Secret accounts for. A volume carries no project, so a name
// that could also be a longer-named project's is left out.
func (s *Service) retainedWithoutSecret(ctx context.Context, ns, project string, have map[string]bool) ([]RetainedAddon, error) {
	pvcs, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=kusoaddon"})
	if err != nil {
		return nil, fmt.Errorf("list kept volumes: %w", err)
	}
	var names []string
	if err := s.Kube.EachCR(ctx, kube.GVRProjects, s.Namespace, func(p *unstructured.Unstructured) { names = append(names, p.GetName()) }); err != nil {
		return nil, err
	}
	byAddon := map[string][]string{}
	for i := range pvcs.Items {
		fqn := pvcs.Items[i].Labels["app.kubernetes.io/instance"]
		if have[fqn] || pvcs.Items[i].DeletionTimestamp != nil || !strings.HasPrefix(fqn, project+"-") ||
			slices.ContainsFunc(names, func(n string) bool { return len(n) > len(project) && strings.HasPrefix(fqn, n+"-") }) {
			continue
		}
		byAddon[fqn] = append(byAddon[fqn], pvcs.Items[i].Name)
	}
	var out []RetainedAddon
	for fqn, vols := range byAddon {
		out = append(out, RetainedAddon{Name: ShortName(project, fqn), Volumes: vols, NeedsAdmin: true, NeedsVersion: true, NeedsKind: true})
	}
	return out, nil
}

// Reattach re-creates a deleted addon over its kept data.
func (s *Service) Reattach(ctx context.Context, project, name string, req ReattachRequest) (*kube.KusoAddon, error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, fmt.Errorf("%w: no kube client", ErrInvalid)
	}
	ns, fqn := s.nsFor(ctx, project), addonCRName(project, name)
	uid, err := s.projectUID(ctx, project)
	if err != nil {
		return nil, err
	}
	ctx, done, err := s.beginOp(ctx, ns, fqn, addonop.Create, 5*time.Minute)
	if err != nil {
		return nil, err
	}
	defer done()
	if _, err := s.Kube.GetKusoAddon(ctx, ns, fqn); err == nil {
		return nil, fmt.Errorf("%w: addon %s/%s exists (or is still being deleted)", ErrConflict, project, name)
	} else if !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read addon: %w", err)
	}
	pvcs, err := s.retainedPVCsForAddon(ctx, ns, fqn)
	if err != nil {
		return nil, err
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, connSecretName(fqn), metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read %s: %w", connSecretName(fqn), err)
	}
	if err == nil && sec.Labels[kube.LabelProject] != project {
		// CRName tolerates pre-qualified names: "foo"+"bar-pg" is also
		// "foo-bar"+"pg".
		return nil, fmt.Errorf("%w: no kept data for addon %s/%s", ErrNotFound, project, name)
	}
	if len(pvcs) == 0 {
		return nil, fmt.Errorf("%w: no kept data for addon %s/%s", ErrNotFound, project, name)
	}
	if err != nil {
		sec = &corev1.Secret{}
	}
	rec := readRecord(sec)
	if (rec == nil || rec.ProjectUID != uid) && !req.Admin {
		return nil, fmt.Errorf("%w: kuso can't tell that the kept data of %s belongs to this project as it is now", ErrNeedsAdmin, name)
	}
	var spec kube.KusoAddonSpec
	if rec != nil {
		spec = rec.Spec
		if req.Version != "" && req.Version != spec.Version {
			return nil, fmt.Errorf("%w: the kept data was written by version %q; a reattach can't change it", ErrInvalid, spec.Version)
		}
		if req.Database != "" && req.Database != spec.Database {
			return nil, fmt.Errorf("%w: the kept data's database is %q; a reattach can't change it", ErrInvalid, spec.Database)
		}
	} else if spec, err = s.specFromKept(ctx, ns, fqn, project, sec, pvcs, req); err != nil {
		return nil, err
	}
	if kind := sec.Labels["kuso.sislelabs.com/addon-kind"]; (req.Kind != "" && req.Kind != spec.Kind) || (kind != "" && kind != spec.Kind) {
		return nil, fmt.Errorf("%w: the kept data is a %s addon's, not %s", ErrInvalid, spec.Kind, firstNonEmpty(req.Kind, kind))
	}
	spec.Project = project
	// Deleted from the recycle bin, where it was stopped.
	spec.Stopped = false
	// Public addresses may have been taken since, and an old image pin may
	// be gone from the registry.
	spec.PublicTCP, spec.WebUI = nil, nil
	spec.ImagePin = variantPin(spec.Variant, spec.Version)
	if b := spec.Backup; b != nil && b.PITR != nil && !b.PITR.Enabled {
		b.PITR = nil
	}
	made := &RepairResult{}
	if err := s.generateSecrets(ctx, ns, fqn, spec, made); err != nil {
		return nil, err
	}
	// The admin who vouches for data of an earlier project of this name
	// vouches for its dumps as well.
	owner := uid
	if rec != nil && req.Admin {
		owner = rec.ProjectUID
	}
	created, err := s.Add(ctx, project, CreateAddonRequest{Name: ShortName(project, fqn), Kind: spec.Kind, Version: spec.Version, HA: spec.HA, reattach: &spec, ExtraAnnotations: rec.backupOwner(owner)})
	if created != nil {
		if aerr := s.annotateConn(ctx, ns, fqn, nil); aerr != nil {
			slog.Default().Warn("addon reattach: clear the recorded settings", "addon", fqn, "err", aerr)
		}
		if qerr := s.queuePasswordRepair(ctx, created, made); qerr != nil {
			return created, errors.Join(err, qerr)
		}
	}
	return created, err
}

// queuePasswordRepair has RunCredentialRecovery tell a datastore that keeps
// its own copy of the password about the new one, once it runs.
func (s *Service) queuePasswordRepair(ctx context.Context, a *kube.KusoAddon, made *RepairResult) error {
	_, passKey, ok := passwordKeys(a.Spec.Kind)
	if len(made.Generated) == 0 || !ok {
		return nil
	}
	pw := s.secretValue(ctx, a.Namespace, connSecretName(a.Name), passKey)
	ch, err := s.recordCredentialChange(ctx, a.Namespace, a.Name, credentialKindDB, a, 0, func() (map[string][]byte, error) {
		return map[string][]byte{credKeyNew: pw, credKeyOld: pw, credKeyPending: []byte("true")}, nil
	})
	if err != nil {
		return fmt.Errorf("the addon is back, but setting its new password failed: %w; run: kuso project addon repair-password %s %s", err, a.Spec.Project, ShortName(a.Spec.Project, a.Name))
	}
	ch.release(ctx)
	return nil
}

// specFromKept rebuilds the settings of an addon deleted before they were
// recorded, from its Secrets and volume. Anything that can't be read back
// must be given.
func (s *Service) specFromKept(ctx context.Context, ns, fqn, project string, sec *corev1.Secret, pvcs []string, req ReattachRequest) (kube.KusoAddonSpec, error) {
	kind := firstNonEmpty(sec.Labels["kuso.sislelabs.com/addon-kind"], req.Kind)
	if kind == "" || req.Version == "" {
		return kube.KusoAddonSpec{}, fmt.Errorf("%w: no record of this addon's settings is left; give the kind and the engine version its data was written by (--kind, --version)", ErrInvalid)
	}
	if len(pvcs) != 1 || strings.HasPrefix(pvcs[0], "cluster/") {
		return kube.KusoAddonSpec{}, fmt.Errorf("%w: a highly available addon deleted before kuso recorded its settings can't be reattached (%s); restore a backup into a new addon", ErrConflict, strings.Join(pvcs, ", "))
	}
	spec := kube.KusoAddonSpec{Kind: kind, Version: req.Version, Size: "small", Database: req.Database,
		Backup: s.createBackup(ctx, fqn, CreateAddonRequest{Kind: kind})}
	pvc, err := s.Kube.Clientset.CoreV1().PersistentVolumeClaims(ns).Get(ctx, pvcs[0], metav1.GetOptions{})
	if err != nil {
		return spec, fmt.Errorf("read %s: %w", pvcs[0], err)
	}
	if q, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		spec.StorageSize = q.String()
	}
	if spec.Database == "" {
		for _, k := range []string{"POSTGRES_DB", "MYSQL_DB", "MONGO_DB", "S3_BUCKET"} {
			if v := string(sec.Data[k]); v != "" && v != project && (validDatabaseName(v) || (kind == "s3" && s3BucketRe.MatchString(v))) {
				spec.Database = v
			}
		}
	}
	if kind == "postgres" && strings.Contains(string(sec.Data["DATABASE_URL"]), "sslmode=require") {
		spec.TLS = "require"
	}
	if kind == "postgres" || kind == "mysql" {
		_, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, fqn+"-admin", metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return spec, fmt.Errorf("read %s-admin: %w", fqn, err)
		}
		spec.AppRole = err == nil
	}
	return spec, nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
