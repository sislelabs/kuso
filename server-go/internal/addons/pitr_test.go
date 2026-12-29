package addons

import (
	"context"
	"errors"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
)

func seedPITRAddon(name string, spec kube.KusoAddonSpec) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{kube.LabelProject: spec.Project}},
		Spec:       spec,
	})
}

var restoreFrom = kube.KusoAddonRestoreFrom{ID: "r1", SourceAddon: "p-db", Image: "i@sha256:1"}

// A restored copy publishes the source's env keys, so nothing may mount it
// on its own: not the add, not a later refresh, not a new service.
func TestAddRestored_IsNeverAutoMounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("p"),
		seedEnv("p", "legacy", "production", "p-legacy-production"),                                    // nil = mount all
		seedEnvSubscribed("p", "api", "production", "p-api-production", []string{"db"}),                // subscribed
		seedEnvSubscribed("p", "ops", "production", "p-ops-production", []string{"db", "db-restored"}), // asked for it
		seedPITRAddon("p-db", kube.KusoAddonSpec{Project: "p", Kind: "postgres"}))
	src, err := s.GetOwned(ctx, "p", "db")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddRestored(ctx, "p", "db-restored", src, restoreFrom, 0); err != nil {
		t.Fatal(err)
	}
	mounted := func(env string) []string {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", env)
		if err != nil {
			t.Fatal(err)
		}
		return e.Spec.EnvFromSecrets
	}
	for _, env := range []string{"p-legacy-production", "p-api-production", "p-ops-production"} {
		if slices.Contains(mounted(env), "p-db-restored-conn") {
			t.Errorf("%s: mounted by the restore", env)
		}
	}
	if err := s.RefreshEnvSecrets(ctx, "p"); err != nil {
		t.Fatal(err)
	}
	for env, want := range map[string]bool{"p-legacy-production": false, "p-api-production": false, "p-ops-production": true} {
		if got := slices.Contains(mounted(env), "p-db-restored-conn"); got != want {
			t.Errorf("%s after a refresh: mounted=%t want %t (%v)", env, got, want, mounted(env))
		}
		if !slices.Contains(mounted(env), "p-db-conn") {
			t.Errorf("%s lost the source's conn: %v", env, mounted(env))
		}
	}
	auto, _ := s.AutoMountConnSecrets(ctx, "p")
	all, _ := s.ConnSecretsForProject(ctx, "p")
	if slices.Contains(auto, "p-db-restored-conn") || !slices.Contains(all, "p-db-restored-conn") {
		t.Errorf("auto=%v all=%v", auto, all)
	}
}

// The copy must match what is inside the source's data directory, and must
// not inherit anything that would make it act like the source.
func TestAddRestored_CarriesDataShapeOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("p"), seedPITRAddon("p-db", kube.KusoAddonSpec{
		Project: "p", Kind: "postgres", Size: "medium", StorageSize: "40Gi", TLS: "require",
		Placement:      &kube.KusoPlacement{Nodes: []string{"n1"}},
		Resources:      map[string]any{"limits": map[string]any{"memory": "2Gi"}},
		PasswordSecret: &kube.KusoSecretKeyRef{Name: "mine"},
		Pooler:         &kube.KusoAddonPooler{Enabled: true},
		PublicTCP:      &kube.KusoAddonPublicTCP{Enabled: true, Port: 30001},
		Backup:         &kube.KusoBackup{Schedule: "0 3 * * *", RetentionDays: 0, Bucket: "other", PITR: &kube.KusoBackupPITR{Enabled: true}},
	}))
	src, _ := s.GetOwned(ctx, "p", "db")
	a, err := s.AddRestored(ctx, "p", "db2", src, restoreFrom, 0)
	if err != nil {
		t.Fatal(err)
	}
	sp := a.Spec
	if sp.Version != "16" || sp.Database != "" || sp.Size != "medium" || sp.StorageSize != "40Gi" || sp.TLS != "require" || sp.AppRole {
		t.Errorf("data shape not carried (an empty source version runs 16, an unset database stays unset): %+v", sp)
	}
	if sp.Placement == nil || sp.Resources == nil || sp.RestoreFrom == nil || *sp.RestoreFrom != restoreFrom {
		t.Errorf("placement/resources/restoreFrom: %+v", sp)
	}
	if sp.PasswordSecret != nil || sp.Pooler != nil || sp.PublicTCP != nil || a.PITREnabled() {
		t.Errorf("inherited source-only settings: %+v", sp)
	}
	if b := sp.Backup; b == nil || b.Schedule != "0 3 * * *" || b.Bucket != "other" || b.RetentionDays != 0 {
		t.Errorf("backup = %+v", sp.Backup)
	}
	if _, err := s.AddRestored(ctx, "p", "db", src, restoreFrom, 0); !errors.Is(err, ErrConflict) {
		t.Errorf("restoring into an existing addon = %v, want ErrConflict", err)
	}
}

// D6-1: the restore unpacks archived WAL next to the data, so the copy's
// disk has room for it on top of the source's.
func TestAddRestored_RoomForTheStagedWAL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("p"), seedPITRAddon("p-db", kube.KusoAddonSpec{Project: "p", Kind: "postgres", Size: "small"}))
	src, _ := s.GetOwned(ctx, "p", "db")
	a, err := s.AddRestored(ctx, "p", "db2", src, restoreFrom, 3<<30)
	if err != nil {
		t.Fatal(err)
	}
	// 5Gi (small) + 3Gi + 0.75Gi, rounded up.
	if a.Spec.StorageSize != "9Gi" {
		t.Errorf("storage = %q, want 9Gi", a.Spec.StorageSize)
	}
}

// The default database is the project's name, which need not be a Postgres
// identifier: the chart quotes it, so the copy must leave it to the chart.
func TestAddRestored_HyphenatedProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("my-app"), seedPITRAddon("my-app-db", kube.KusoAddonSpec{Project: "my-app", Kind: "postgres"}))
	src, err := s.GetOwned(ctx, "my-app", "db")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.AddRestored(ctx, "my-app", "db2", src, restoreFrom, 0)
	if err != nil || a.Spec.Database != "" {
		t.Fatalf("AddRestored = %+v, %v", a, err)
	}
}

func TestSetPITR(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("p"),
		seedPITRAddon("p-db", kube.KusoAddonSpec{Project: "p", Kind: "postgres", Version: "18"}),
		seedPITRAddon("p-old", kube.KusoAddonSpec{Project: "p", Kind: "postgres", Version: "15"}),
		seedPITRAddon("p-ha", kube.KusoAddonSpec{Project: "p", Kind: "postgres", Version: "17", HA: true}),
		seedPITRAddon("p-ext", kube.KusoAddonSpec{Project: "p", Kind: "postgres", External: &kube.KusoAddonExternal{SecretName: "x"}}),
		seedPITRAddon("p-shared", kube.KusoAddonSpec{Project: "p", Kind: "postgres", UseInstanceAddon: "pg"}),
		seedPITRAddon("p-my", kube.KusoAddonSpec{Project: "p", Kind: "mysql"}),
		seedPITRAddon("p-x-db", kube.KusoAddonSpec{Project: "p-x", Kind: "postgres"}))
	for _, n := range []string{"old", "ext", "shared", "my"} {
		if _, err := s.SetPITR(ctx, "p", n, true); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", n, err)
		}
	}
	if _, err := s.SetPITR(ctx, "p", "p-x-db", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("sibling project's addon: %v, want ErrNotFound", err)
	}
	if a, err := s.SetPITR(ctx, "p", "ha", true); err != nil || !a.PITREnabled() {
		t.Errorf("ha: %+v %v", a, err)
	}
	a, err := s.SetPITR(ctx, "p", "db", true)
	if err != nil || !a.PITREnabled() || a.Annotations[pitr.EnabledAtAnnotation] == "" {
		t.Fatalf("enable: %+v %v", a, err)
	}
	if a.Spec.Backup.RetentionDays != DefaultBackupRetentionDays || a.Spec.Backup.Schedule != "" {
		t.Errorf("enable changed the dump settings: %+v", a.Spec.Backup)
	}
	// An unrelated backup edit keeps it on.
	days := 30
	if a, err = s.Update(ctx, "p", "db", UpdateAddonRequest{Backup: &UpdateBackupPatch{RetentionDays: &days}}); err != nil || !a.PITREnabled() {
		t.Errorf("a retention edit dropped pitr: %+v %v", a.Spec.Backup, err)
	}
	if a, err = s.SetPITR(ctx, "p", "db", false); err != nil || a.PITREnabled() || a.Annotations[pitr.CleanupAnnotation] == "" {
		t.Errorf("disable: %+v %v", a, err)
	}
	if a, err = s.SetPITR(ctx, "p", "db", true); err != nil || a.Annotations[pitr.CleanupAnnotation] != "" {
		t.Errorf("re-enable left a pending cleanup: %+v %v", a.Annotations, err)
	}
}
