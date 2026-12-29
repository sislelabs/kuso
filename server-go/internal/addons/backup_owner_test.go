package addons

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

var firstLife = time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)

// age gives a fake CR the identity a real apiserver would have.
func age(t *testing.T, s *Service, ns, name, uid string) {
	t.Helper()
	u, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	u.SetUID(types.UID(uid))
	u.SetCreationTimestamp(metav1.NewTime(firstLife))
	if _, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Update(context.Background(), u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func ownerOf(t *testing.T, s *Service, ns, name string) kube.BackupOwner {
	t.Helper()
	a, err := s.Kube.GetKusoAddon(context.Background(), ns, name)
	if err != nil {
		t.Fatal(err)
	}
	return kube.BackupOwnerOf(a)
}

// A reattach keeps the addon's backups: within the project that deleted it,
// and when an admin vouches that an earlier project's data is this one's.
func TestReattach_KeepsBackups(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		uid  types.UID
		want bool
	}{{"same project", "u1", true}, {"another project of that name", "u2", true}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := fakeService(t, seedProjUID("alpha", "u1"), typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
				ObjectMeta: metav1.ObjectMeta{Name: "alpha-pg", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
				Spec:       kube.KusoAddonSpec{Project: "alpha", Kind: "postgres", Version: "16"},
			}))
			s.Kube.Clientset = kubefake.NewSimpleClientset(addonPVC("data-alpha-pg-0", "alpha-pg"), keptConn("alpha", "alpha-pg", "postgres", map[string]string{"POSTGRES_PASSWORD": "pw"}))
			age(t, s, "kuso", "alpha-pg", "a1")
			if err := s.Delete(ctx, "alpha", "pg"); err != nil {
				t.Fatal(err)
			}
			p, err := s.Kube.Dynamic.Resource(kube.GVRProjects).Namespace("kuso").Get(ctx, "alpha", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			p.SetUID(tc.uid)
			if _, err := s.Kube.Dynamic.Resource(kube.GVRProjects).Namespace("kuso").Update(ctx, p, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Reattach(ctx, "alpha", "pg", ReattachRequest{Admin: true}); err != nil {
				t.Fatal(err)
			}
			if got := ownerOf(t, s, "kuso", "alpha-pg").Claims("a1"); got != tc.want {
				t.Errorf("owns the deleted addon's backups: %t, want %t", got, tc.want)
			}
		})
	}
}

func setProjectUID(t *testing.T, s *Service, project, uid string) {
	t.Helper()
	api := s.Kube.Dynamic.Resource(kube.GVRProjects).Namespace("kuso")
	p, err := api.Get(context.Background(), project, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	p.SetUID(types.UID(uid))
	if _, err := api.Update(context.Background(), p, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// Deleting an instance-shared addon keeps its database, and adding it again
// hands the database back: so are its dumps, unless the project is another
// one by then or the database was dropped meanwhile.
func TestInstanceReAdd_KeepsBackups(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, uid string
		drop      bool
		want      bool
	}{{"same project", "u1", false, true}, {"another project of that name", "u2", false, false}, {"database dropped", "u1", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			p := uniqueProject(t)
			s, adminDSN := instancePGService(t, p)
			dropTestIdent(t, adminDSN, pgIdentifier(p, "db"))
			setProjectUID(t, s, p, "u1")
			ns, fqn := "kuso-"+p, p+"-db"
			if err := instanceAdd(s, p, "db"); err != nil {
				t.Fatal(err)
			}
			age(t, s, ns, fqn, "a1")
			if err := s.DeleteWith(ctx, p, "db", DeleteOptions{}); err != nil {
				t.Fatal(err)
			}
			if tc.drop {
				if err := s.dropInstanceAddonDB(ctx, adminDSN, p, "db"); err != nil {
					t.Fatal(err)
				}
			}
			setProjectUID(t, s, p, tc.uid)
			if err := instanceAdd(s, p, "db"); err != nil {
				t.Fatal(err)
			}
			if got := ownerOf(t, s, ns, fqn).Claims("a1"); got != tc.want {
				t.Errorf("owns the deleted addon's dumps: %t, want %t", got, tc.want)
			}
			if sec, _ := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, fqn+"-conn", metav1.GetOptions{}); sec.Annotations[retainedSpecAnnotation] != "" {
				t.Error("the record of the deleted addon is still there")
			}
		})
	}
}

// After a cluster rebuild the tenant CR and its conn Secret are back but the
// shared server is empty, and may not be up yet. The queued creation is
// retried until the role and database exist with the restored password.
func TestQueuedInstanceProvision_RetriesUntilServerIsUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	p := uniqueProject(t)
	s, adminDSN := instancePGService(t, p)
	ident := pgIdentifier(p, "db")
	dropTestIdent(t, adminDSN, ident)
	if err := instanceAdd(s, p, "db"); err != nil {
		t.Fatal(err)
	}
	want := connDSN(t, s, p, "db")
	if err := s.dropInstanceAddonDB(ctx, adminDSN, p, "db"); err != nil {
		t.Fatal(err)
	}
	ns, fqn := "kuso-"+p, p+"-db"
	a, err := s.Kube.GetKusoAddon(ctx, ns, fqn)
	if err != nil {
		t.Fatal(err)
	}
	if err := QueueInstanceProvision(ctx, s.Kube, a); err != nil {
		t.Fatal(err)
	}
	setDSN := func(v string) {
		t.Helper()
		sec, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Get(ctx, "kuso-instance-shared", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		sec.Data = map[string][]byte{"INSTANCE_ADDON_PG_DSN_ADMIN": []byte(v)}
		if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Update(ctx, sec, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	queued := func() *corev1.Secret {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, fqn+credentialChangeSuffix, metav1.GetOptions{})
		if err != nil {
			return nil
		}
		return sec
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	setDSN("postgres://nobody:x@127.0.0.1:1/postgres?sslmode=disable")
	for range 2 {
		if err := s.recoverCredentialChanges(ctx, logger); err != nil {
			t.Fatal(err)
		}
		if queued() == nil {
			t.Fatal("given up while the shared server was down")
		}
	}
	setDSN(adminDSN)
	if err := s.recoverCredentialChanges(ctx, logger); err != nil {
		t.Fatal(err)
	}
	if queued() != nil {
		t.Error("still queued after it worked")
	}
	if err := pingDSN(want); err != nil {
		t.Errorf("the restored credentials don't work: %v", err)
	}
}
