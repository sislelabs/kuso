package addons

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// A purge must not report success while data is left: whichever of its steps
// fails, the error says so, and the purge can be run again.
func TestDeleteWith_PurgeReportsWhatIsLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct{ verb, resource string }{
		{"list", "persistentvolumeclaims"}, {"delete", "persistentvolumeclaims"}, {"delete", "secrets"}, {"get", "secrets"},
	} {
		t.Run(c.verb+" "+c.resource, func(t *testing.T) {
			s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-files", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
				Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "s3"},
			}))
			cs := kubefake.NewSimpleClientset(retainedAddonObjects("alpha", "alpha-files")...)
			s.Kube.Clientset = cs
			broken := true
			cs.PrependReactor(c.verb, c.resource, func(a k8stesting.Action) (bool, runtime.Object, error) {
				if g, ok := a.(interface{ GetName() string }); ok && c.resource == "secrets" && g.GetName() != "alpha-files-root" {
					return false, nil, nil
				}
				if broken {
					return true, nil, apierrors.NewInternalError(errors.New("boom"))
				}
				return false, nil, nil
			})
			if err := s.DeleteWith(ctx, "alpha", "files", DeleteOptions{PurgeData: true}); !errors.Is(err, ErrPurgeIncomplete) {
				t.Fatalf("err = %v, want ErrPurgeIncomplete", err)
			}
			if _, err := s.Kube.GetKusoAddon(ctx, "kuso", "alpha-files"); !apierrors.IsNotFound(err) {
				t.Errorf("the addon itself: %v", err)
			}
			if err := s.DeleteWith(ctx, "alpha", "files", DeleteOptions{PurgeData: true}); err == nil {
				t.Error("a second purge that fails too reported success")
			}
			broken = false
			if err := s.DeleteWith(ctx, "alpha", "files", DeleteOptions{PurgeData: true}); err != nil {
				t.Fatalf("again: %v", err)
			}
			if pvcs, _ := cs.CoreV1().PersistentVolumeClaims("kuso").List(ctx, metav1.ListOptions{}); len(pvcs.Items) != 0 {
				t.Error("data volume survived")
			}
			if secs, _ := cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{}); len(secs.Items) != 0 {
				t.Errorf("%d Secrets survived, first %s", len(secs.Items), secs.Items[0].Name)
			}
		})
	}
}

// With the shared server out of reach the purge deletes nothing, so it can be
// tried again while kuso still knows where the database is.
func TestDeleteWith_PurgeInstanceServerDown(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", UseInstanceAddon: "pg"},
	}))
	s.Kube.Clientset = kubefake.NewSimpleClientset()
	if err := s.DeleteWith(ctx, "alpha", "db", DeleteOptions{PurgeData: true}); !errors.Is(err, ErrPurge) {
		t.Fatalf("err = %v, want ErrPurge", err)
	}
	if _, err := s.Kube.GetKusoAddon(ctx, "kuso", "alpha-db"); err != nil {
		t.Errorf("the addon is gone: %v", err)
	}
	if err := s.DeleteWith(ctx, "alpha", "db", DeleteOptions{}); err != nil {
		t.Errorf("a delete that keeps the data needs no server: %v", err)
	}
}

// A tenant deleted with its data kept: purging it later, alone or with its
// project, drops the database and not just the Secret that names it.
func TestPurge_RetainedInstanceDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, how := range []string{"addon", "project"} {
		t.Run(how, func(t *testing.T) {
			p := uniqueProject(t)
			s, adminDSN := instancePGService(t, p)
			ident := pgIdentifier(p, "db")
			dropTestIdent(t, adminDSN, ident)
			if _, err := s.Add(ctx, p, CreateAddonRequest{Name: "db", Kind: "postgres", UseInstanceAddon: "pg"}); err != nil {
				t.Fatal(err)
			}
			if err := s.Delete(ctx, p, "db"); err != nil || !dbExists(t, adminDSN, ident) {
				t.Fatalf("plain delete: %v, database there: %v", err, dbExists(t, adminDSN, ident))
			}
			purge := func() error { return s.DeleteWith(ctx, p, "db", DeleteOptions{PurgeData: true}) }
			if how == "project" {
				purge = func() error { return s.PurgeRetainedDatabases(ctx, "kuso-"+p, p) }
			}
			if err := s.PurgeRetainedDatabases(ctx, "kuso-"+p, "somebody-else"); err != nil || !dbExists(t, adminDSN, ident) {
				t.Fatalf("another project's purge: %v", err)
			}
			if err := purge(); err != nil {
				t.Fatal(err)
			}
			if dbExists(t, adminDSN, ident) {
				t.Error("the database is still there")
			}
			if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso-"+p).Get(ctx, p+"-db-conn", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
				t.Errorf("conn secret: %v", err)
			}
		})
	}
}

// The teardown of a clone says when its database was left on the server.
func TestCleanupInstanceAddon_ReportsFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-staging", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelEnv: "staging"}},
		Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", UseInstanceAddon: "pg"},
	}))
	s.Kube.Clientset = kubefake.NewSimpleClientset(connSecret("alpha-db-staging-conn"))
	if err := s.CleanupInstanceAddon(ctx, "alpha", "db-staging"); err == nil {
		t.Error("nothing was dropped and no error")
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "alpha-db-staging-conn", metav1.GetOptions{}); err != nil {
		t.Errorf("the Secret that leads to the database: %v", err)
	}
}

// M6: deleted with its project, the addon's settings are recorded, so an
// instance admin brings it back with its schedule and its older dumps.
func TestReattach_AfterProjectDelete(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	spec := kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "16", StorageSize: "40Gi", Backup: &kube.KusoBackup{Schedule: "0 3 * * *", RetentionDays: 30}}
	a := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso", UID: "addon-1", CreationTimestamp: metav1.NewTime(firstLife), Labels: map[string]string{kube.LabelProject: "alpha"}}, Spec: spec}
	before := fakeService(t, seedProjUID("alpha", "u1"))
	cs := kubefake.NewSimpleClientset(addonPVC("data-alpha-pg-0", "alpha-pg"), keptConn("alpha", "alpha-pg", "postgres", nil))
	before.Kube.Clientset = cs
	before.KeepData(ctx, "kuso", "alpha", a)

	s := fakeService(t, seedProjUID("alpha", "u2"))
	s.Kube.Clientset = cs
	l, err := s.ListRetained(ctx, "alpha")
	if err != nil || len(l) != 1 || l[0].NeedsVersion || !l[0].NeedsAdmin || l[0].Version != "16" {
		t.Fatalf("retained = %+v %v", l, err)
	}
	if _, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{}); !errors.Is(err, ErrNeedsAdmin) {
		t.Errorf("a new project of the same name is not the old one: %v", err)
	}
	got, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Admin: true})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Backup == nil || got.Spec.Backup.Schedule != "0 3 * * *" || got.Spec.StorageSize != "40Gi" {
		t.Errorf("spec = %+v", got.Spec)
	}
	if want := kube.BackupOwnerOf(a).Annotation(); want == "" || got.Annotations[kube.AnnotationBackupOwner] != want {
		t.Errorf("backup owner = %q, want %q", got.Annotations[kube.AnnotationBackupOwner], want)
	}
}

// Settings that had to be guessed still get the schedule a new addon gets.
func TestReattach_UnrecordedGetsDefaultSchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProjUID("alpha", "u1"))
	s.Kube.Clientset = kubefake.NewSimpleClientset(addonPVC("data-alpha-pg-0", "alpha-pg"), keptConn("alpha", "alpha-pg", "postgres", nil), connSecret(kube.BackupSecretName))
	got, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Admin: true, Version: "16"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Backup == nil || got.Spec.Backup.Schedule != DefaultBackupSchedule("alpha-pg") {
		t.Errorf("backup = %+v", got.Spec.Backup)
	}
}
