package addons

import (
	"context"
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

func wantRefusal(t *testing.T, what string, err, sentinel error, text string) {
	t.Helper()
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), text) {
		t.Errorf("%s: got %v, want %v mentioning %q", what, err, sentinel, text)
	}
}

func TestUpdate_LiveAddonKeepsHAAndDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"), seedAddonSpec("alpha", "pg", kube.KusoAddonSpec{Kind: "postgres", Database: "app"}))
	on, off, other, same := true, false, "other", "app"

	_, err := s.Update(ctx, "alpha", "pg", UpdateAddonRequest{HA: &on})
	wantRefusal(t, "ha on", err, ErrConflict, "changing HA")
	_, err = s.Update(ctx, "alpha", "pg", UpdateAddonRequest{Database: &other})
	wantRefusal(t, "database rename", err, ErrConflict, "changing the database name")

	got, err := s.Update(ctx, "alpha", "pg", UpdateAddonRequest{HA: &off, Database: &same})
	if err != nil || got.Spec.HA || got.Spec.Database != "app" {
		t.Errorf("unchanged ha and database: %v, spec %+v", err, got)
	}
}

func TestAdd_InstanceAddonShape(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProj("alpha"))

	// Refused on its shape, before anything is read: the project is not there.
	_, err := s.Add(ctx, "missing", CreateAddonRequest{Name: "cache", Kind: "redis", UseInstanceAddon: "shared"})
	wantRefusal(t, "redis on a shared server", err, ErrInvalid, "useInstanceAddon only supports kind=postgres")
	_, err = s.Add(ctx, "alpha", CreateAddonRequest{
		Name: "db", Kind: "postgres", UseInstanceAddon: "shared", External: &kube.KusoAddonExternal{SecretName: "mine"},
	})
	wantRefusal(t, "external and shared", err, ErrInvalid, "mutually exclusive")
}

func TestPlainPoolerWithTLSRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pooled := &kube.KusoAddonPooler{Enabled: true}
	s := fakeService(t, seedProj("alpha"),
		seedAddonSpec("alpha", "tls", kube.KusoAddonSpec{Kind: "postgres", TLS: "require"}),
		seedAddonSpec("alpha", "pooled", kube.KusoAddonSpec{Kind: "postgres", Pooler: pooled}),
		seedAddonSpec("alpha", "both", kube.KusoAddonSpec{Kind: "postgres", TLS: "require", Pooler: pooled}),
		seedAddonSpec("alpha", "ha", kube.KusoAddonSpec{Kind: "postgres", HA: true, TLS: "require"}),
	)
	on, require, days := true, "require", 3

	_, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "db", Kind: "postgres", TLS: "require", Pooler: pooled})
	wantRefusal(t, "create", err, ErrInvalid, "POOLER_URL would not be encrypted")
	_, err = s.Update(ctx, "alpha", "tls", UpdateAddonRequest{Pooler: &AddonPoolerPatch{Enabled: &on}})
	wantRefusal(t, "pooler on a tls addon", err, ErrInvalid, "POOLER_URL would not be encrypted")
	_, err = s.Update(ctx, "alpha", "pooled", UpdateAddonRequest{TLS: &require})
	wantRefusal(t, "tls on a pooled addon", err, ErrInvalid, "POOLER_URL would not be encrypted")

	if _, err := s.Update(ctx, "alpha", "both", UpdateAddonRequest{TLS: &require, Backup: &UpdateBackupPatch{RetentionDays: &days}}); err != nil {
		t.Errorf("an addon that already has both refused another change: %v", err)
	}
	if _, err := s.Update(ctx, "alpha", "ha", UpdateAddonRequest{Pooler: &AddonPoolerPatch{Enabled: &on}}); err != nil {
		t.Errorf("the HA pooler serves TLS, refused: %v", err)
	}
}

func TestAdd_RefusesRestoreDrillDatabaseName(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProj("alpha"))
	_, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "db", Kind: "postgres", Database: "kuso_drill_1700000000"})
	wantRefusal(t, "drill name", err, ErrInvalid, "restore drills")
}
