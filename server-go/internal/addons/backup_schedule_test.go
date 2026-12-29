package addons

import (
	"context"
	"errors"
	"testing"
)

func TestBackupSchedule_StoredAsKubernetesTakesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for in, want := range map[string]string{"0 3 * * 7": "0 3 * * 0", "0 25 * * *": "", "0 3 0 * *": ""} {
		check := func(how string, s *Service, err error) {
			t.Helper()
			if want == "" {
				if !errors.Is(err, ErrInvalid) {
					t.Errorf("%s with %q: err = %v, want ErrInvalid", how, in, err)
				}
				return
			}
			if err != nil {
				t.Errorf("%s with %q: %v", how, in, err)
				return
			}
			a, err := s.Kube.GetKusoAddon(ctx, "kuso", "alpha-pg")
			if err != nil || a.Spec.Backup.Schedule != want {
				t.Errorf("%s with %q stored %+v (%v), want %q", how, in, a.Spec.Backup, err, want)
			}
		}
		s := fakeServiceWithSecrets(t, seedProj("alpha"))
		_, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres", BackupSchedule: &in})
		check("create", s, err)

		s = fakeServiceWithSecrets(t, seedProj("alpha"))
		none := ""
		if _, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "pg", Kind: "postgres", BackupSchedule: &none}); err != nil {
			t.Fatal(err)
		}
		_, err = s.Update(ctx, "alpha", "pg", UpdateAddonRequest{Backup: &UpdateBackupPatch{Schedule: &in}})
		check("update", s, err)
	}
}
