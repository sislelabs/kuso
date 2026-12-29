package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// 0023 raises the seeded small preset's memory limit to 1Gi now that small
// is the default, and leaves a preset an admin edited alone.
func TestMigration0023_RaisesOnlyTheSeededSmallLimit(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	var body string
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.version == 23 {
			body = m.body
		}
	}
	if !strings.Contains(body, "podsize-small") {
		t.Fatal("migration 0023 not found")
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "PodSize"`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.ExecContext(context.Background(), `DELETE FROM "PodSize"`) })
	seeded := []PodSize{
		{ID: "podsize-small", Name: "small", CPURequest: "50m", MemoryRequest: "128Mi", MemoryLimit: "512Mi",
			Description: sql.NullString{String: "light apps and workers", Valid: true}},
		{ID: "podsize-medium", Name: "medium", CPURequest: "100m", MemoryRequest: "256Mi", MemoryLimit: "1Gi",
			Description: sql.NullString{String: "default for most web apps", Valid: true}},
	}
	for i := range seeded {
		if err := d.CreatePodSize(ctx, &seeded[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, body); err != nil {
		t.Fatalf("apply 0023: %v", err)
	}
	got := map[string]PodSize{}
	list, err := d.ListPodSizes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range list {
		got[p.Name] = p
	}
	if s := got["small"]; s.MemoryLimit != "1Gi" || s.MemoryRequest != "128Mi" || s.Description.String != "default for most apps and workers" {
		t.Errorf("seeded small after 0023 = %+v; want 128Mi request, 1Gi limit, new description", s)
	}
	if m := got["medium"]; m.MemoryLimit != "1Gi" || m.MemoryRequest != "256Mi" || m.Description.String != "busier web apps" {
		t.Errorf("seeded medium after 0023 = %+v; want unchanged sizes, new description", m)
	}

	edited := PodSize{ID: "podsize-small", Name: "small", CPURequest: "50m", MemoryRequest: "128Mi", MemoryLimit: "768Mi",
		Description: sql.NullString{String: "light apps and workers", Valid: true}}
	if _, err := d.ExecContext(ctx, `DELETE FROM "PodSize"`); err != nil {
		t.Fatal(err)
	}
	if err := d.CreatePodSize(ctx, &edited); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, body); err != nil {
		t.Fatalf("apply 0023 again: %v", err)
	}
	list, _ = d.ListPodSizes(ctx)
	if len(list) != 1 || list[0].MemoryLimit != "768Mi" || list[0].Description.String != "light apps and workers" {
		t.Errorf("edited small after 0023 = %+v; want it untouched", list)
	}
}
