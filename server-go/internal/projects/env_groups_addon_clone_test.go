package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

func envGroupAddonFixture(t *testing.T, spec kube.KusoAddonSpec) *Service {
	t.Helper()
	spec.Project = "acme"
	return fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080, SubscribedAddons: []string{"db"}}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		typedSeed(kube.GVRAddons, "KusoAddon", "acme-db", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "acme-db", Namespace: "kuso", Labels: map[string]string{labelProject: "acme"}},
			Spec:       spec,
		}),
	)
}

// An env-group copy must not inherit production's public TCP port (two
// IngressRouteTCPs on one entrypoint), HA or backups.
func TestCreateEnvGroup_CloneStripsPublicTCPHABackup(t *testing.T) {
	t.Parallel()
	s := envGroupAddonFixture(t, kube.KusoAddonSpec{
		Kind:      "postgres",
		HA:        true,
		PublicTCP: &kube.KusoAddonPublicTCP{Enabled: true, Port: 30001},
		Backup:    &kube.KusoBackup{Schedule: "0 3 * * *", PITR: &kube.KusoBackupPITR{Enabled: true}},
		// Inherited, the clone's StatefulSet would restore production data.
		RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "r1"},
	})
	sum, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"})
	if err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	if sum.Warnings == nil {
		t.Error("warnings must be a non-nil list on create")
	}
	clone, err := s.Kube.GetKusoAddon(context.Background(), "kuso", "acme-db-staging")
	if err != nil {
		t.Fatalf("get clone: %v", err)
	}
	if clone.Spec.PublicTCP != nil || clone.Spec.HA || clone.Spec.Backup != nil || clone.Spec.RestoreFrom != nil {
		t.Fatalf("clone kept prod-only config: publicTCP=%+v ha=%v backup=%+v", clone.Spec.PublicTCP, clone.Spec.HA, clone.Spec.Backup)
	}
}

// An external addon can't be copied; a "fresh" copy used to point at the
// prod secret with no conn mirrored (CreateContainerConfigError).
func TestCreateEnvGroup_RefusesFreshExternalAddon(t *testing.T) {
	t.Parallel()
	s := envGroupAddonFixture(t, kube.KusoAddonSpec{Kind: "postgres", External: &kube.KusoAddonExternal{SecretName: "psdb-creds"}})
	_, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
	if a, _ := s.Kube.GetKusoAddon(context.Background(), "kuso", "acme-db-staging"); a != nil {
		t.Fatal("clone was created despite the refusal")
	}
	// Shared is the explicit opt-in.
	if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{
		Name: "staging", AddonPolicy: map[string]AddonPolicy{"db": AddonShared},
	}); err != nil {
		t.Fatalf("shared external: %v", err)
	}
}

func TestCreateEnvGroup_RefusesRetainedCloneData(t *testing.T) {
	t.Parallel()
	s := envGroupAddonFixture(t, kube.KusoAddonSpec{Kind: "postgres"})
	s.Kube.Clientset = k8sfake.NewSimpleClientset(&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{
		Name: "data-acme-db-staging-0", Namespace: "kuso",
		Labels: map[string]string{"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "acme-db-staging"},
	}})
	_, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

// DATA-10: the instance-shared leftovers (conn Secret, database) are only
// visible to the addons preflight; a refusal there must stop the create
// before any clone is written.
func TestCreateEnvGroup_RunsAddonPreflightBeforeCreating(t *testing.T) {
	t.Parallel()
	s := envGroupAddonFixture(t, kube.KusoAddonSpec{Kind: "postgres", UseInstanceAddon: "pg"})
	var gotShort, gotInstance string
	s.PreflightEnvAddonClone = func(_ context.Context, _, short, instance string) error {
		gotShort, gotInstance = short, instance
		return fmt.Errorf("%w: database from a previous clone still exists", addons.ErrConflict)
	}
	_, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if gotShort != "db-staging" || gotInstance != "pg" {
		t.Fatalf("preflight called with %q/%q", gotShort, gotInstance)
	}
	if a, _ := s.Kube.GetKusoAddon(context.Background(), "kuso", "acme-db-staging"); a != nil {
		t.Fatal("clone was created despite the refusal")
	}
}

func TestCreateEnvGroup_RejectsOverlongDerivedNames(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "frontend-dashboard-x", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "frontend-dashboard-x", "production", "main", "acme-frontend-dashboard-x-production"),
	)
	name := "client-demo-2026xx" // acme-frontend-dashboard-x-client-demo-2026xx-production = 55
	_, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: name})
	if !errors.Is(err, ErrInvalid) || !errors.Is(err, kube.ErrNameTooLong) {
		t.Fatalf("err = %v, want ErrInvalid wrapping ErrNameTooLong", err)
	}
	if svc, _ := s.Kube.GetKusoService(context.Background(), "kuso", "acme-frontend-dashboard-x-"+name); svc != nil {
		t.Fatal("service clone created before the name check")
	}
}

// An addon in the recycle bin isn't copied: the copy would inherit its stop
// and outlive the bin's purge.
func TestCreateEnvGroup_SkipsBinnedAddon(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080, SubscribedAddons: []string{"db"}}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		typedSeed(kube.GVRAddons, "KusoAddon", "acme-db", &kube.KusoAddon{
			ObjectMeta: metav1.ObjectMeta{Name: "acme-db", Namespace: "kuso", Labels: map[string]string{labelProject: "acme"},
				Annotations: map[string]string{kube.AnnInBin: "2026-12-03T00:00:00Z"}},
			Spec: kube.KusoAddonSpec{Project: "acme", Kind: "postgres"},
		}),
	)
	ctx := context.Background()
	if _, err := s.CreateEnvGroup(ctx, "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	if c, _ := s.Kube.GetKusoAddon(ctx, "kuso", "acme-db-staging"); c != nil {
		t.Fatal("a binned addon was copied into the group")
	}
}

// Nor is a service in the recycle bin: the copy sat outside the bin, so
// purging the service left it behind and starting it brought it back.
func TestCreateEnvGroup_SkipsBinnedService(t *testing.T) {
	t.Parallel()
	binned := seedService("acme", "old", kube.KusoServiceSpec{Project: "acme", Port: 8080, Stopped: true})
	binned.obj.SetAnnotations(map[string]string{kube.AnnInBin: "2026-12-03T00:00:00Z"})
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		binned,
		seedEnv("acme", "old", "production", "main", "acme-old-production"),
	)
	ctx := context.Background()
	if _, err := s.CreateEnvGroup(ctx, "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	if c, _ := s.Kube.GetKusoService(ctx, "kuso", "acme-web-staging"); c == nil {
		t.Fatal("the live service was not copied")
	}
	if c, _ := s.Kube.GetKusoService(ctx, "kuso", "acme-old-staging"); c != nil {
		t.Fatal("a binned service was copied into the group")
	}
	if e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-old-staging"); e != nil {
		t.Fatal("a binned service got an env in the group")
	}
}

// Nor can a binned service be given a new environment by hand.
func TestAddEnvironment_RefusesBinnedService(t *testing.T) {
	t.Parallel()
	binned := seedService("acme", "old", kube.KusoServiceSpec{Project: "acme", Port: 8080, Stopped: true})
	binned.obj.SetAnnotations(map[string]string{kube.AnnInBin: "2026-12-03T00:00:00Z"})
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		binned,
		seedEnv("acme", "old", "production", "main", "acme-old-production"),
	)
	_, err := s.AddEnvironment(context.Background(), "acme", "old", CreateEnvRequest{Name: "qa", Branch: "main"})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "recycle bin") {
		t.Fatalf("err = %v, want a recycle-bin conflict", err)
	}
}

// The copy runs single-node, where the pooler has no TLS: an HA tls=require
// source's copy publishes the database itself as POOLER_URL instead.
func TestCreateEnvGroup_CloneOfHATLSPoolerKeepsThePooledPathEncrypted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ha, direct bool
	}{
		"ha source":                    {true, true},
		"source already has plaintext": {false, false},
	} {
		s := envGroupAddonFixture(t, kube.KusoAddonSpec{Kind: "postgres", HA: c.ha, TLS: "require", Pooler: &kube.KusoAddonPooler{Enabled: true, PoolSize: 7}})
		if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
			t.Fatalf("%s: CreateEnvGroup: %v", name, err)
		}
		clone, err := s.Kube.GetKusoAddon(context.Background(), "kuso", "acme-db-staging")
		if err != nil {
			t.Fatalf("%s: get clone: %v", name, err)
		}
		if p := clone.Spec.Pooler; p == nil || !p.Enabled || p.PoolSize != 7 || p.Direct != c.direct || clone.Spec.TLS != "require" {
			t.Errorf("%s: clone tls=%q pooler=%+v, want direct=%v", name, clone.Spec.TLS, p, c.direct)
		}
		src, _ := s.Kube.GetKusoAddon(context.Background(), "kuso", "acme-db")
		if src.Spec.Pooler.Direct {
			t.Errorf("%s: the source's pooler was changed", name)
		}
	}
}
