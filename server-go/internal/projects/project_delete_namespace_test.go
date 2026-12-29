package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// Bug #20: `kuso project delete e2e --purge-data` on a project with its own
// namespace (kuso-e2e) left the namespace behind holding KusoRun CRs (+ their
// helm release Secrets), every keep-policy addon conn Secret (live
// credentials for deleted databases), the mirrored kuso-backup-s3 credential
// and a cert-manager `<env>-tls` Secret from an env deleted earlier.

const e2eNS = "kuso-e2e"

func nsSeed(gvr schema.GroupVersionResource, kind string, obj metav1.Object, full any) seed {
	sd := typedSeed(gvr, kind, obj.GetName(), full)
	sd.obj.SetNamespace(obj.GetNamespace())
	return sd
}

type deleteNSFixture struct {
	s   *Service
	dyn *dynamicfake.FakeDynamicClient
	cs  *kubefake.Clientset
}

func newDeleteNSFixture(t *testing.T, ns string, nsObj *corev1.Namespace, extraSecrets ...*corev1.Secret) deleteNSFixture {
	t.Helper()
	listKinds := map[schema.GroupVersionResource]string{
		kube.GVRKuso:         "KusoList",
		kube.GVRProjects:     "KusoProjectList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons:       "KusoAddonList",
		kube.GVRBuilds:       "KusoBuildList",
		kube.GVRCrons:        "KusoCronList",
		kube.GVRRuns:         "KusoRunList",
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)

	projNS := ns
	if ns == "kuso" {
		projNS = ""
	}
	seeds := []seed{
		seedProject("e2e", kube.KusoProjectSpec{Namespace: projNS}),
		// Sibling project whose name extends "e2e-": its resources in a
		// shared namespace must never be mistaken for e2e's.
		seedProject("e2e-api", kube.KusoProjectSpec{}),
		nsSeed(kube.GVRServices, "KusoService", &metav1.ObjectMeta{Name: "e2e-api", Namespace: ns}, &kube.KusoService{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-api", Namespace: ns, Labels: map[string]string{labelProject: "e2e", labelService: "api"}},
		}),
		nsSeed(kube.GVRAddons, "KusoAddon", &metav1.ObjectMeta{Name: "e2e-db", Namespace: ns}, &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-db", Namespace: ns, Labels: map[string]string{labelProject: "e2e"}},
			Spec:       kube.KusoAddonSpec{Kind: "postgres"},
		}),
		nsSeed(kube.GVRRuns, "KusoRun", &metav1.ObjectMeta{Name: "e2e-api-run-a", Namespace: ns}, &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-run-a", Namespace: ns, Labels: map[string]string{labelProject: "e2e"}},
			Spec:       kube.KusoRunSpec{Project: "e2e", Service: "e2e-api"},
		}),
		nsSeed(kube.GVRRuns, "KusoRun", &metav1.ObjectMeta{Name: "e2e-api-run-b", Namespace: ns}, &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-run-b", Namespace: ns, Labels: map[string]string{labelProject: "e2e"}},
			Spec:       kube.KusoRunSpec{Project: "e2e", Service: "e2e-api"},
		}),
		nsSeed(kube.GVRCrons, "KusoCron", &metav1.ObjectMeta{Name: "e2e-api-nightly", Namespace: ns}, &kube.KusoCron{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-nightly", Namespace: ns, Labels: map[string]string{labelProject: "e2e"}},
			Spec:       kube.KusoCronSpec{Project: "e2e"},
		}),
		// Another project's run in the same namespace (only reachable in
		// the shared home-namespace case) must survive.
		nsSeed(kube.GVRRuns, "KusoRun", &metav1.ObjectMeta{Name: "e2e-api-x-run-z", Namespace: ns}, &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-x-run-z", Namespace: ns, Labels: map[string]string{labelProject: "e2e-api"}},
			Spec:       kube.KusoRunSpec{Project: "e2e-api", Service: "e2e-api-x"},
		}),
	}
	for _, sd := range seeds {
		if err := dyn.Tracker().Create(sd.gvr, sd.obj, sd.obj.GetNamespace()); err != nil {
			t.Fatalf("seed %s: %v", sd.obj.GetName(), err)
		}
	}

	keep := map[string]string{"helm.sh/resource-policy": "keep"}
	certAnn := func(cert string) map[string]string {
		return map[string]string{"cert-manager.io/certificate-name": cert}
	}
	objs := []runtime.Object{
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kuso"}},
		// Live addon's conn Secret.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-db-conn", Namespace: ns,
			Labels: map[string]string{labelProject: "e2e", "kuso.sislelabs.com/addon": "e2e-db"}, Annotations: keep}},
		// Env-clone addon whose CR is already gone; keep policy left the
		// Secret behind.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-db-staging-conn", Namespace: ns,
			Labels: map[string]string{labelProject: "e2e", "kuso.sislelabs.com/addon": "e2e-db-staging"}, Annotations: keep}},
		// cert-manager Secret of a preview env deleted before the project.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-qa-pr-1-tls", Namespace: ns,
			Labels: map[string]string{"controller.cert-manager.io/fao": "true"}, Annotations: certAnn("e2e-api-qa-pr-1-tls")},
			Type: corev1.SecretTypeTLS},
		// Sibling project e2e-api's cert Secret: shares the "e2e-api-" prefix.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-api-x-production-tls", Namespace: "kuso",
			Annotations: certAnn("e2e-api-x-production-tls")}, Type: corev1.SecretTypeTLS},
		// Home namespace's own backup credential: must never be touched.
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: "kuso",
			Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}},
	}
	if ns != "kuso" {
		objs = append(objs,
			&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-backup-s3", Namespace: ns,
				Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}},
		)
	}
	if nsObj != nil {
		objs = append(objs, nsObj)
	}
	for _, sec := range extraSecrets {
		objs = append(objs, sec)
	}
	cs := kubefake.NewSimpleClientset(objs...)
	return deleteNSFixture{s: New(&kube.Client{Dynamic: dyn, Clientset: cs}, "kuso"), dyn: dyn, cs: cs}
}

func kusoCreatedNS(name string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:        name,
		Labels:      map[string]string{kube.ManagedByLabel: kube.ManagedByValue},
		Annotations: map[string]string{kube.NamespaceCreatedByKusoAnnotation: "true"},
	}}
}

func (f deleteNSFixture) secretExists(t *testing.T, ns, name string) bool {
	t.Helper()
	_, err := f.cs.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("get secret %s/%s: %v", ns, name, err)
	}
	return err == nil
}

func (f deleteNSFixture) namespaceExists(t *testing.T, name string) bool {
	t.Helper()
	_, err := f.cs.CoreV1().Namespaces().Get(context.Background(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("get namespace %s: %v", name, err)
	}
	return err == nil
}

func (f deleteNSFixture) crExists(t *testing.T, gvr schema.GroupVersionResource, ns, name string) bool {
	t.Helper()
	_, err := f.dyn.Resource(gvr).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		t.Fatalf("get %s %s/%s: %v", gvr.Resource, ns, name, err)
	}
	return err == nil
}

func TestDeleteProject_PurgeRemovesEverythingInKusoCreatedNamespace(t *testing.T) {
	t.Parallel()
	f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS))
	if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
		t.Fatalf("DeleteWithOptions: %v", err)
	}
	for _, name := range []string{"e2e-api-run-a", "e2e-api-run-b"} {
		if f.crExists(t, kube.GVRRuns, e2eNS, name) {
			t.Errorf("KusoRun %s survived project delete", name)
		}
	}
	if f.crExists(t, kube.GVRCrons, e2eNS, "e2e-api-nightly") {
		t.Error("KusoCron survived project delete")
	}
	for _, name := range []string{"e2e-db-conn", "e2e-db-staging-conn", "kuso-backup-s3", "e2e-api-qa-pr-1-tls"} {
		if f.secretExists(t, e2eNS, name) {
			t.Errorf("Secret %s/%s survived purge delete", e2eNS, name)
		}
	}
	if f.namespaceExists(t, e2eNS) {
		t.Error("kuso-created project namespace survived purge delete")
	}
	if !f.namespaceExists(t, "kuso") {
		t.Fatal("home namespace deleted")
	}
	if !f.secretExists(t, "kuso", "kuso-backup-s3") {
		t.Error("home kuso-backup-s3 deleted")
	}
}

// Without --purge-data the addon PVCs stay so a recreate can reuse the data;
// the conn Secret holds the password that data was initialised with, so it
// must stay too, and so must the namespace the PVCs live in.
func TestDeleteProject_NoPurgeKeepsConnSecretsAndNamespace(t *testing.T) {
	t.Parallel()
	f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS))
	if err := f.s.Delete(context.Background(), "e2e"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if f.crExists(t, kube.GVRRuns, e2eNS, "e2e-api-run-a") {
		t.Error("KusoRun survived project delete")
	}
	for _, name := range []string{"e2e-db-conn", "e2e-db-staging-conn"} {
		if !f.secretExists(t, e2eNS, name) {
			t.Errorf("conn Secret %s deleted without purge-data; retained PVC would lose its password", name)
		}
	}
	for _, name := range []string{"kuso-backup-s3", "e2e-api-qa-pr-1-tls"} {
		if f.secretExists(t, e2eNS, name) {
			t.Errorf("Secret %s survived project delete", name)
		}
	}
	if !f.namespaceExists(t, e2eNS) {
		t.Error("namespace deleted without purge-data; retained PVCs went with it")
	}
}

// A namespace the user pre-created (and labelled managed-by=kuso so kuso
// would adopt it) is not kuso's to delete, even on purge.
func TestDeleteProject_PurgeKeepsAdoptedNamespace(t *testing.T) {
	t.Parallel()
	adopted := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:   e2eNS,
		Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue},
	}}
	f := newDeleteNSFixture(t, e2eNS, adopted)
	if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
		t.Fatalf("DeleteWithOptions: %v", err)
	}
	if !f.namespaceExists(t, e2eNS) {
		t.Fatal("deleted a namespace kuso did not create")
	}
	if f.secretExists(t, e2eNS, "e2e-db-conn") || f.secretExists(t, e2eNS, "kuso-backup-s3") {
		t.Error("kuso-minted Secrets survived purge in adopted namespace")
	}
}

// Home-namespace project: never delete the home namespace or its backup
// credential, and never touch a sibling project's runs or cert Secrets.
func TestDeleteProject_PurgeInHomeNamespaceLeavesSiblingsAlone(t *testing.T) {
	t.Parallel()
	f := newDeleteNSFixture(t, "kuso", nil)
	if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
		t.Fatalf("DeleteWithOptions: %v", err)
	}
	if !f.namespaceExists(t, "kuso") {
		t.Fatal("home namespace deleted")
	}
	if !f.secretExists(t, "kuso", "kuso-backup-s3") {
		t.Error("home kuso-backup-s3 deleted")
	}
	if f.crExists(t, kube.GVRRuns, "kuso", "e2e-api-run-a") {
		t.Error("own KusoRun survived")
	}
	if !f.crExists(t, kube.GVRRuns, "kuso", "e2e-api-x-run-z") {
		t.Error("sibling project's KusoRun deleted")
	}
	if !f.secretExists(t, "kuso", "e2e-api-x-production-tls") {
		t.Error("sibling project e2e-api's cert Secret deleted")
	}
	if f.secretExists(t, "kuso", "e2e-db-conn") {
		t.Error("conn Secret survived purge")
	}
}

// A delete that removed the project but couldn't remove one leftover (live:
// RBAC forbade deleting the namespace) must be distinguishable from a
// failed delete: the handler still has to run its DB cleanup — stale
// project grants would otherwise re-attach to a project reborn under the
// same name — and report the leftover as a warning, not a bare 500.
func TestDeleteProject_LeftoversAreDistinguishable(t *testing.T) {
	t.Parallel()
	f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS))
	f.cs.PrependReactor("delete", "namespaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "namespaces"}, e2eNS, nil)
	})
	err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true})
	if !errors.Is(err, ErrCleanupOrphans) {
		t.Fatalf("err = %v, want ErrCleanupOrphans", err)
	}
}

// kuso-minted Jobs (snapshot, seed, restore) outlived their project until
// their TTL — or forever, for ones created before a TTL existed.
func TestDeleteProject_RemovesProjectJobs(t *testing.T) {
	t.Parallel()
	f := newDeleteNSFixture(t, "kuso", nil)
	jobs := f.cs.BatchV1().Jobs("kuso")
	mk := func(name, project string) {
		if _, err := jobs.Create(context.Background(), &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "kuso", Labels: map[string]string{"kuso.sislelabs.com/project": project},
		}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	mk("e2e-db-snapshot-1", "e2e")
	mk("e2e-api-db-snapshot-1", "e2e-api")
	if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil && !errors.Is(err, ErrCleanupOrphans) {
		t.Fatalf("DeleteWithOptions: %v", err)
	}
	if _, err := jobs.Get(context.Background(), "e2e-db-snapshot-1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("project Job survived the delete (err=%v)", err)
	}
	if _, err := jobs.Get(context.Background(), "e2e-api-db-snapshot-1", metav1.GetOptions{}); err != nil {
		t.Errorf("sibling project's Job was deleted: %v", err)
	}
}

// BLOB-11: --purge-data deleted the <addon>-backup-key Secrets (project
// label + keep policy) and then the namespace, while the dumps stayed in the
// bucket, now undecryptable. Later the namespace was kept instead, with its
// buildkit and registry credentials. Now the key is copied into the home
// namespace and the namespace goes.
func TestDeleteProject_PurgeKeepsBackupKeys(t *testing.T) {
	t.Parallel()
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-db-backup-key", Namespace: e2eNS,
		Labels: map[string]string{labelProject: "e2e", backup.KeyRoleLabel: backup.KeyRoleValue,
			"kuso.sislelabs.com/addon": "e2e-db", "app.kubernetes.io/managed-by": "Helm"},
		Annotations: map[string]string{"helm.sh/resource-policy": "keep", backup.KeyExportedAtAnnotation: "2026-12-01T00:00:00Z"}},
		Data: map[string][]byte{backup.KeySecretKey: []byte("k1")}}
	f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS), key)
	if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
		t.Fatalf("DeleteWithOptions: %v", err)
	}
	if f.namespaceExists(t, e2eNS) {
		t.Error("purge kept the project namespace")
	}
	cp, err := f.cs.CoreV1().Secrets("kuso").Get(context.Background(), backup.ArchivedKeySecretName(backup.KeyID("k1")), metav1.GetOptions{})
	if err != nil {
		t.Fatalf("no copy of the backup key in the home namespace; the dumps are unreadable: %v", err)
	}
	if string(cp.Data[backup.KeySecretKey]) != "k1" {
		t.Errorf("copied key = %q, want k1", cp.Data[backup.KeySecretKey])
	}
	if cp.Labels[backup.KeyRoleLabel] != backup.KeyRoleValue || cp.Labels[labelProject] != "e2e" || cp.Labels["kuso.sislelabs.com/addon"] != "e2e-db" {
		t.Errorf("copy lost the labels export and health find it by: %v", cp.Labels)
	}
	if _, helm := cp.Labels["app.kubernetes.io/managed-by"]; helm {
		t.Error("copy claims helm ownership")
	}
	if cp.Annotations[backup.KeyArchivedFromAnnotation] != e2eNS+"/e2e-db-backup-key" ||
		cp.Annotations[backup.KeyExportedAtAnnotation] != "2026-12-01T00:00:00Z" {
		t.Errorf("copy annotations = %v", cp.Annotations)
	}

	// The fake client doesn't cascade a namespace delete.
	if err := f.cs.CoreV1().Secrets(e2eNS).Delete(context.Background(), "e2e-db-backup-key", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	// Recreating the project brings the key back where the addon chart's
	// lookup finds it, so a re-added e2e-db can restore the old dumps.
	if _, err := f.s.Create(context.Background(), CreateProjectRequest{Name: "e2e"}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	back, err := f.cs.CoreV1().Secrets(e2eNS).Get(context.Background(), "e2e-db-backup-key", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("recreated project has no backup key: %v", err)
	}
	if string(back.Data[backup.KeySecretKey]) != "k1" || back.Annotations["meta.helm.sh/release-name"] != "e2e-db" ||
		back.Annotations["meta.helm.sh/release-namespace"] != e2eNS || back.Labels["app.kubernetes.io/managed-by"] != "Helm" {
		t.Errorf("restored key not adoptable by the e2e-db release: labels %v annotations %v", back.Labels, back.Annotations)
	}
}

// A copy that can't be made keeps the namespace, and with it the key.
func TestDeleteProject_PurgeKeepsNamespaceWhenKeyCopyFails(t *testing.T) {
	t.Parallel()
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-db-backup-key", Namespace: e2eNS,
		Labels: map[string]string{labelProject: "e2e", backup.KeyRoleLabel: backup.KeyRoleValue}},
		Data: map[string][]byte{backup.KeySecretKey: []byte("k1")}}
	clash := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: backup.ArchivedKeySecretName(backup.KeyID("k1")), Namespace: "kuso"},
		Data: map[string][]byte{backup.KeySecretKey: []byte("other")}}
	f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS), key, clash)
	err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true})
	if !errors.Is(err, ErrCleanupOrphans) {
		t.Fatalf("err = %v, want ErrCleanupOrphans", err)
	}
	if !f.namespaceExists(t, e2eNS) || !f.secretExists(t, e2eNS, "e2e-db-backup-key") {
		t.Error("deleted the only copy of the backup key")
	}
}

func retainedConn(ns, fqn, project string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: fqn + "-conn", Namespace: ns,
		Labels:      map[string]string{labelProject: project, "app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": fqn},
		Annotations: map[string]string{"helm.sh/resource-policy": "keep"}}}
}

func (f deleteNSFixture) addonPVC(t *testing.T, ns, fqn string) {
	t.Helper()
	if _, err := f.cs.CoreV1().PersistentVolumeClaims(ns).Create(context.Background(), &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data-" + fqn + "-0", Namespace: ns,
			Labels: map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": fqn}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func (f deleteNSFixture) pvcExists(ns, fqn string) bool {
	_, err := f.cs.CoreV1().PersistentVolumeClaims(ns).Get(context.Background(), "data-"+fqn+"-0", metav1.GetOptions{})
	return err == nil
}

// H5: --purge-data said "PVCs purged" but kept the data of addons removed
// before the project was.
func TestDeleteProject_PurgeTakesEarlierRemovedAddons(t *testing.T) {
	t.Parallel()
	t.Run("shared namespace", func(t *testing.T) {
		f := newDeleteNSFixture(t, "kuso", nil,
			retainedConn("kuso", "e2e-cache", "e2e"), retainedConn("kuso", "e2e-api-old", "e2e-api"))
		for _, fqn := range []string{"e2e-db", "e2e-cache", "e2e-api-old"} {
			f.addonPVC(t, "kuso", fqn)
		}
		if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
			t.Fatal(err)
		}
		if f.pvcExists("kuso", "e2e-db") || f.pvcExists("kuso", "e2e-cache") {
			t.Error("data of the project's addons survived the purge")
		}
		if !f.pvcExists("kuso", "e2e-api-old") {
			t.Error("another project's kept data was deleted")
		}
	})
	t.Run("data nobody can be tied to is reported", func(t *testing.T) {
		f := newDeleteNSFixture(t, "kuso", nil)
		f.addonPVC(t, "kuso", "e2e-mystery")
		err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true})
		if !errors.Is(err, ErrCleanupOrphans) || !strings.Contains(err.Error(), "data-e2e-mystery-0") {
			t.Errorf("err = %v, want the kept volume named", err)
		}
		if !f.pvcExists("kuso", "e2e-mystery") {
			t.Error("deleted a volume that can't be tied to the project")
		}
	})
	t.Run("own namespace", func(t *testing.T) {
		key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "e2e-db-backup-key", Namespace: e2eNS,
			Labels: map[string]string{labelProject: "e2e", backup.KeyRoleLabel: backup.KeyRoleValue}}}
		f := newDeleteNSFixture(t, e2eNS, kusoCreatedNS(e2eNS), key)
		f.addonPVC(t, e2eNS, "e2e-cache")
		if err := f.s.DeleteWithOptions(context.Background(), "e2e", DeleteProjectOptions{PurgeData: true}); err != nil {
			t.Fatal(err)
		}
		if f.pvcExists(e2eNS, "e2e-cache") {
			t.Error("data of an earlier removed addon survived the purge")
		}
	})
	t.Run("kept without purge", func(t *testing.T) {
		f := newDeleteNSFixture(t, "kuso", nil, retainedConn("kuso", "e2e-cache", "e2e"))
		f.addonPVC(t, "kuso", "e2e-cache")
		if err := f.s.Delete(context.Background(), "e2e"); err != nil {
			t.Fatal(err)
		}
		if !f.pvcExists("kuso", "e2e-cache") {
			t.Error("a plain delete removed data")
		}
	})
}
