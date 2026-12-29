package addons

import (
	"context"
	"errors"
	"testing"

	"kuso/server/internal/kube"
)

// P5: a dry run reports the fields an update changes, runs every check
// Update runs, and writes nothing.
func TestPreviewUpdate(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProj("alpha"),
		seedAddonSpec("alpha", "pg", kube.KusoAddonSpec{Kind: "postgres", Version: "16", Size: "small", StorageSize: "20Gi"}),
	)
	ctx := context.Background()
	size, days := "medium", 9
	prev, err := s.PreviewUpdate(ctx, "alpha", "pg", UpdateAddonRequest{Size: &size, Backup: &UpdateBackupPatch{RetentionDays: &days}})
	if err != nil {
		t.Fatal(err)
	}
	fields := map[string]AddonChange{}
	for _, c := range prev.Changes {
		fields[c.Field] = c
	}
	if c := fields["size"]; c.From != "small" || c.To != "medium" {
		t.Errorf("size change = %+v (all: %+v)", c, prev.Changes)
	}
	if _, ok := fields["backup"]; !ok || !prev.Restarts || !prev.DryRun {
		t.Errorf("preview = %+v", prev)
	}
	cur, err := s.GetOwned(ctx, "alpha", "pg")
	if err != nil || cur.Spec.Size != "small" || cur.Spec.Backup != nil {
		t.Errorf("a dry run wrote: %+v %v", cur.Spec, err)
	}
	v := "17"
	if _, err := s.PreviewUpdate(ctx, "alpha", "pg", UpdateAddonRequest{Version: &v}); !errors.Is(err, ErrConflict) {
		t.Errorf("a refused change must be refused in the dry run too: %v", err)
	}
}
