// Package clusterstate archives the half of a kuso instance that lives in
// kube rather than in Postgres: its CRs, and the Secrets holding the GitHub
// App, instance DSNs, every service's env values and every database
// password. The control-plane pg_dump has none of it.
package clusterstate

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/addons"
	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

const schemaVersion = 1

// maxArchive bounds a decompressed archive.
const maxArchive = 256 << 20

// Secret is one archived Secret.
type Secret struct {
	Namespace   string                  `json:"namespace"`
	Name        string                  `json:"name"`
	Type        corev1.SecretType       `json:"type,omitempty"`
	Labels      map[string]string       `json:"labels,omitempty"`
	Annotations map[string]string       `json:"annotations,omitempty"`
	Owners      []metav1.OwnerReference `json:"owners,omitempty"`
	Data        map[string][]byte       `json:"data"`
}

// Archive is everything needed to put the kube half back.
type Archive struct {
	SchemaVersion int                         `json:"schemaVersion"`
	CreatedAt     string                      `json:"createdAt"`
	HomeNamespace string                      `json:"homeNamespace"`
	Namespaces    []string                    `json:"namespaces"`
	Secrets       []Secret                    `json:"secrets"`
	Objects       []unstructured.Unstructured `json:"objects"`
}

// kinds in restore order: an object comes after what it refers to. Builds
// and runs are history and are left out.
var kinds = []struct {
	gvr  schema.GroupVersionResource
	kind string
}{
	{kube.GVRKuso, "Kuso"},
	{kube.GVRProjects, "KusoProject"},
	{kube.GVRAddons, "KusoAddon"},
	{kube.GVRServices, "KusoService"},
	{kube.GVREnvironments, "KusoEnvironment"},
	{kube.GVRCrons, "KusoCron"},
}

// skipSecret: what a rebuilt cluster makes for itself, or must not get back.
func skipSecret(s *corev1.Secret) bool {
	switch s.Type {
	case "helm.sh/release.v1", corev1.SecretTypeServiceAccountToken, corev1.SecretTypeBootstrapToken:
		return true
	}
	if s.Annotations["cert-manager.io/certificate-name"] != "" {
		return true
	}
	for _, o := range s.OwnerReferences {
		// CNPG's, cert-manager's and per-Job copies die with their owner.
		if !strings.HasPrefix(o.APIVersion, kube.GroupName+"/") {
			return true
		}
	}
	if addonop.IsLock(s) {
		return true
	}
	n := s.Name
	return n == kube.ControlPlaneBackupKeySecret || // seals this archive
		(strings.HasPrefix(n, "kuso-postgres-") && n != "kuso-postgres-backup") ||
		strings.HasPrefix(n, "kuso-registry") || strings.HasPrefix(n, "kuso-buildkit") || strings.HasPrefix(n, "kuso-restore-data-") ||
		n == "kuso-server-singletons"
}

// Collect reads the archive from the cluster.
func Collect(ctx context.Context, kc *kube.Client, homeNS string) (*Archive, error) {
	a := &Archive{SchemaVersion: schemaVersion, CreatedAt: time.Now().UTC().Format(time.RFC3339), HomeNamespace: homeNS}
	projects, err := kc.ListKusoProjects(ctx, homeNS)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	seen := map[string]bool{homeNS: true}
	a.Namespaces = []string{homeNS}
	for i := range projects {
		if ns := projects[i].Spec.Namespace; ns != "" && !seen[ns] {
			seen[ns] = true
			a.Namespaces = append(a.Namespaces, ns)
		}
	}
	sort.Strings(a.Namespaces[1:])
	// Cluster-wide and paged, not one LIST per namespace and kind: at 100
	// projects that was 700 sequential calls and ~1 MB of helm release
	// Secrets per namespace, past the caller's two minutes.
	order := make(map[string]int, len(a.Namespaces))
	for i, ns := range a.Namespaces {
		order[ns] = i
	}
	err = eachPage(func(opts metav1.ListOptions) (string, error) {
		opts.FieldSelector = "type!=helm.sh/release.v1"
		list, err := kc.Clientset.CoreV1().Secrets("").List(ctx, opts)
		if err != nil {
			return "", err
		}
		for i := range list.Items {
			s := &list.Items[i]
			if _, ours := order[s.Namespace]; !ours || skipSecret(s) {
				continue
			}
			a.Secrets = append(a.Secrets, Secret{Namespace: s.Namespace, Name: s.Name, Type: s.Type, Labels: s.Labels,
				Annotations: cleanAnnotations(s.Annotations), Owners: s.OwnerReferences, Data: s.Data})
		}
		return list.Continue, nil
	})
	if err != nil {
		return nil, fmt.Errorf("list secrets: %w", err)
	}
	sort.SliceStable(a.Secrets, func(i, j int) bool { return order[a.Secrets[i].Namespace] < order[a.Secrets[j].Namespace] })
	for _, k := range kinds {
		from := len(a.Objects)
		err := eachPage(func(opts metav1.ListOptions) (string, error) {
			list, err := kc.Dynamic.Resource(k.gvr).List(ctx, opts)
			if err != nil {
				return "", err
			}
			for i := range list.Items {
				u := &list.Items[i]
				if _, ours := order[u.GetNamespace()]; ours && u.GetDeletionTimestamp() == nil {
					a.Objects = append(a.Objects, cleanObject(*u, k.gvr, k.kind))
				}
			}
			return list.GetContinue(), nil
		})
		if err != nil {
			if apierrors.IsNotFound(err) && k.gvr == kube.GVRKuso {
				continue // an install without the config CRD
			}
			return nil, fmt.Errorf("list %s: %w", k.gvr.Resource, err)
		}
		objs := a.Objects[from:]
		sort.SliceStable(objs, func(i, j int) bool { return order[objs[i].GetNamespace()] < order[objs[j].GetNamespace()] })
	}
	return a, nil
}

const listPage = 500

// eachPage calls list until it returns no continue token.
func eachPage(list func(metav1.ListOptions) (string, error)) error {
	opts := metav1.ListOptions{Limit: listPage}
	for {
		next, err := list(opts)
		if err != nil || next == "" {
			return err
		}
		opts = metav1.ListOptions{Limit: listPage, Continue: next}
	}
}

func cleanAnnotations(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if k != "kubectl.kubernetes.io/last-applied-configuration" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ownsBackups: the kinds whose identity decides who owns a backup. A
// project's is compared, an addon's or environment's is carried over.
var ownsBackups = map[string]bool{"KusoProject": true, "KusoAddon": true, "KusoEnvironment": true}

// addonDropSpec and addonDropAnnotations describe what was once done to the
// database the old cluster had. Carried onto the empty one a restore brings
// up, they would be done again, or claim to have been.
var (
	addonDropSpec        = []string{"restoreFrom"}
	addonDropAnnotations = []string{pitr.CleanupAnnotation, pitr.RestoreResultAnnotation, kube.AnnotationPGUpgrade, kube.AnnotationFrozenFor}
)

// dropOneShots readies an archived object for a cluster without its data.
func dropOneShots(u *unstructured.Unstructured) {
	if u.GetKind() != "KusoAddon" {
		return
	}
	ann := u.GetAnnotations()
	if _, copied, _ := unstructured.NestedMap(u.Object, "spec", "restoreFrom"); copied {
		if ann == nil {
			ann = map[string]string{}
		}
		// Still a copy of another addon, which no service may get unasked.
		ann[kube.AnnotationStandby] = "true"
	}
	for _, k := range addonDropSpec {
		unstructured.RemoveNestedField(u.Object, "spec", k)
	}
	for _, k := range addonDropAnnotations {
		delete(ann, k)
	}
	u.SetAnnotations(cleanAnnotations(ann))
}

// carryBackups keeps u's claim on the backups its original owned only while
// u is still in the project it was archived from; another project of that
// name must be handed them by an admin.
func carryBackups(u *unstructured.Unstructured, sameProject map[string]bool) {
	if u.GetKind() == "KusoProject" || u.GetAnnotations()[kube.AnnotationBackupOwner] == "" {
		return
	}
	project, _, _ := unstructured.NestedString(u.Object, "spec", "project")
	if sameProject[project] || project == pitr.InstanceProject {
		return
	}
	ann := u.GetAnnotations()
	delete(ann, kube.AnnotationBackupOwner)
	u.SetAnnotations(cleanAnnotations(ann))
}

// sameLineage reports whether live is the archived project or was restored
// from it.
func sameLineage(archived, live *unstructured.Unstructured) bool {
	var was kube.BackupOwner
	if json.Unmarshal([]byte(archived.GetAnnotations()[kube.AnnotationBackupOwner]), &was) != nil {
		return false
	}
	own := kube.BackupOwnerOf(live)
	for _, uid := range was.UIDs {
		if own.Claims(string(uid)) {
			return true
		}
	}
	return false
}

func cleanObject(u unstructured.Unstructured, gvr schema.GroupVersionResource, kind string) unstructured.Unstructured {
	out := *u.DeepCopy()
	out.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
	for _, f := range []string{"uid", "resourceVersion", "generation", "creationTimestamp", "managedFields", "finalizers", "selfLink"} {
		unstructured.RemoveNestedField(out.Object, "metadata", f)
	}
	ann := cleanAnnotations(out.GetAnnotations())
	// Restore re-creates the object under a new UID and creation time, which
	// is what decides whose backups are whose.
	if v := kube.BackupOwnerOf(&u).Annotation(); v != "" && ownsBackups[kind] {
		if ann == nil {
			ann = map[string]string{}
		}
		ann[kube.AnnotationBackupOwner] = v
	}
	out.SetAnnotations(ann)
	unstructured.RemoveNestedField(out.Object, "status")
	return out
}

// Seal encodes and encrypts an archive under the control-plane backup key.
func Seal(a *Archive, key string) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := json.NewEncoder(zw).Encode(a); err != nil {
		return nil, fmt.Errorf("encode archive: %w", err)
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return backup.SealBytes(buf.Bytes(), key)
}

// ErrWrongKey: the archive can't be opened with the key given.
var ErrWrongKey = errors.New("the archive does not open with this key")

// Open decrypts and decodes a sealed archive.
func Open(r io.Reader, key string) (*Archive, error) {
	dr, err := backup.NewDecryptReader(r, key)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWrongKey, err)
	}
	zr, err := gzip.NewReader(dr)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWrongKey, err)
	}
	raw, err := io.ReadAll(io.LimitReader(zr, maxArchive+1))
	if err != nil {
		return nil, fmt.Errorf("archive is damaged: %w", err)
	}
	if len(raw) > maxArchive {
		return nil, fmt.Errorf("archive is larger than %d MiB", maxArchive>>20)
	}
	var a Archive
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("decode archive: %w", err)
	}
	if a.SchemaVersion != schemaVersion {
		return nil, fmt.Errorf("archive schema %d is not supported (this server reads %d)", a.SchemaVersion, schemaVersion)
	}
	return &a, nil
}

// Report says what a restore did, as "<kind> <namespace>/<name>".
type Report struct {
	DryRun  bool     `json:"dryRun"`
	Created []string `json:"created"`
	// Unchanged exist with the same content.
	Unchanged []string `json:"unchanged"`
	// Kept exist with other content and were left alone; name one in
	// overwrite to replace it (Secrets only).
	Kept        []string `json:"kept"`
	Overwritten []string `json:"overwritten"`
	Failed      []string `json:"failed"`
}

// Options of a restore.
type Options struct {
	DryRun bool
	// Overwrite names Secrets ("<namespace>/<name>") to replace.
	Overwrite map[string]bool
}

// Restore creates whatever is missing. It never changes or deletes an
// existing object, except Secrets named in opts.Overwrite.
func Restore(ctx context.Context, kc *kube.Client, homeNS string, a *Archive, opts Options) (*Report, error) {
	if a.HomeNamespace != homeNS {
		return nil, fmt.Errorf("the archive is from namespace %q, this kuso runs in %q", a.HomeNamespace, homeNS)
	}
	rep := &Report{DryRun: opts.DryRun, Created: []string{}, Unchanged: []string{}, Kept: []string{}, Overwritten: []string{}, Failed: []string{}}
	fail := func(what string, err error) { rep.Failed = append(rep.Failed, what+": "+err.Error()) }
	allowed := map[string]bool{}
	for _, ns := range a.Namespaces {
		if ns != homeNS {
			// Adopting a namespace grants kuso-server write access to it, so
			// only one that is new or already kuso's will do.
			cur, err := kc.Clientset.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
			if err != nil && !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("read namespace %s: %w", ns, err)
			}
			if err == nil && cur.Labels[kube.ManagedByLabel] != kube.ManagedByValue {
				fail("Namespace "+ns, errors.New("exists and is not kuso's"))
				continue
			}
			if !opts.DryRun {
				if err := kc.EnsureNamespace(ctx, ns); err != nil {
					return nil, err
				}
			}
		}
		allowed[ns] = true
	}
	// Secrets first: the addon charts look up existing ones and reuse their
	// passwords and backup keys instead of minting new ones.
	var owned []Secret
	for i := range a.Secrets {
		s := a.Secrets[i]
		id, what := s.Namespace+"/"+s.Name, "Secret "+s.Namespace+"/"+s.Name
		if !allowed[s.Namespace] || s.Name == kube.ControlPlaneBackupKeySecret {
			fail(what, errors.New("not a kuso namespace or not restorable"))
			continue
		}
		cs := kc.Clientset.CoreV1().Secrets(s.Namespace)
		cur, err := cs.Get(ctx, s.Name, metav1.GetOptions{})
		switch {
		case err == nil && reflect.DeepEqual(nonNil(cur.Data), nonNil(s.Data)):
			rep.Unchanged = append(rep.Unchanged, what)
		case err == nil && !opts.Overwrite[id]:
			rep.Kept = append(rep.Kept, what)
		case err == nil:
			if !opts.DryRun {
				cur.Data = s.Data
				if _, err := cs.Update(ctx, cur, metav1.UpdateOptions{}); err != nil {
					fail(what, err)
					continue
				}
			}
			rep.Overwritten = append(rep.Overwritten, what)
		case apierrors.IsNotFound(err):
			if !opts.DryRun {
				sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: s.Name, Namespace: s.Namespace, Labels: s.Labels, Annotations: s.Annotations}, Type: s.Type, Data: s.Data}
				if _, err := cs.Create(ctx, sec, metav1.CreateOptions{}); err != nil {
					fail(what, err)
					continue
				}
				if len(s.Owners) > 0 {
					owned = append(owned, s)
				}
			}
			rep.Created = append(rep.Created, what)
		default:
			fail(what, err)
		}
	}
	uids := map[string]types.UID{}
	gvrOf := map[string]schema.GroupVersionResource{}
	for _, k := range kinds {
		gvrOf[k.kind] = k.gvr
	}
	sameProject := map[string]bool{}
	for i := range a.Objects {
		u := a.Objects[i].DeepCopy()
		dropOneShots(u)
		carryBackups(u, sameProject)
		kind, ns := u.GetKind(), u.GetNamespace()
		what := kind + " " + ns + "/" + u.GetName()
		gvr, ok := gvrOf[kind]
		if !ok || !allowed[ns] {
			fail(what, errors.New("not a kuso object"))
			continue
		}
		res := kc.Dynamic.Resource(gvr).Namespace(ns)
		cur, err := res.Get(ctx, u.GetName(), metav1.GetOptions{})
		switch {
		case err == nil:
			uids[what] = cur.GetUID()
			if kind == "KusoProject" {
				sameProject[u.GetName()] = sameLineage(u, cur)
			}
			if reflect.DeepEqual(cur.Object["spec"], a.Objects[i].Object["spec"]) {
				rep.Unchanged = append(rep.Unchanged, what)
			} else {
				rep.Kept = append(rep.Kept, what)
			}
		case apierrors.IsNotFound(err):
			if kind == "KusoProject" {
				sameProject[u.GetName()] = true
			}
			if !opts.DryRun {
				u.SetOwnerReferences(relink(u.GetOwnerReferences(), ns, uids))
				created, err := res.Create(ctx, u, metav1.CreateOptions{})
				if err != nil {
					fail(what, err)
					continue
				}
				uids[what] = created.GetUID()
				if err := queueTenant(ctx, kc, created); err != nil {
					fail(what, err)
				}
			}
			rep.Created = append(rep.Created, what)
		default:
			fail(what, err)
		}
	}
	for _, s := range owned {
		refs := relink(s.Owners, s.Namespace, uids)
		if len(refs) == 0 {
			continue
		}
		patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"ownerReferences": refs}})
		if err == nil {
			_, err = kc.Clientset.CoreV1().Secrets(s.Namespace).Patch(ctx, s.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		}
		if err != nil {
			fail("Secret "+s.Namespace+"/"+s.Name+" owner", err)
		}
	}
	return rep, nil
}

// queueTenant: an instance-shared addon is a database on another server,
// which the operator does not create.
func queueTenant(ctx context.Context, kc *kube.Client, u *unstructured.Unstructured) error {
	if u.GetKind() != "KusoAddon" {
		return nil
	}
	if shared, _, _ := unstructured.NestedString(u.Object, "spec", "useInstanceAddon"); shared == "" {
		return nil
	}
	return addons.QueueInstanceProvision(ctx, kc, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: u.GetName(), Namespace: u.GetNamespace(), UID: u.GetUID()},
	})
}

// relink points owner references at the new cluster's objects. An owner
// that isn't there is dropped: a dangling UID would have the garbage
// collector delete the object again.
func relink(refs []metav1.OwnerReference, ns string, uids map[string]types.UID) []metav1.OwnerReference {
	var out []metav1.OwnerReference
	for _, r := range refs {
		if uid := uids[r.Kind+" "+ns+"/"+r.Name]; uid != "" {
			r.UID = uid
			out = append(out, r)
		}
	}
	return out
}

func nonNil(m map[string][]byte) map[string][]byte {
	if m == nil {
		return map[string][]byte{}
	}
	return m
}
