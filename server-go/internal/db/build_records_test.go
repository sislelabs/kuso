package db

import (
	"context"
	"slices"
	"testing"
	"time"
)

// TestBuildRecord_SaveListUpsert covers the archive round-trip + the
// upsert-on-re-save behavior the poller relies on (a build re-observed
// at terminal phase refreshes its row instead of erroring).
func TestBuildRecord_SaveListUpsert(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()

	rec := BuildRecord{
		BuildName: "refiner-web-abc123",
		Project:   "refiner",
		Service:   "web",
		Branch:    "main",
		CommitSha: "abc123",
		ImageTag:  "abc123",
		Status:    "succeeded",
	}
	if err := d.SaveBuildRecord(ctx, rec); err != nil {
		t.Fatalf("save: %v", err)
	}

	got, err := d.ListBuildRecords(ctx, "refiner", "web", 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d records, want 1", len(got))
	}
	if got[0].BuildName != rec.BuildName || got[0].Status != "succeeded" || got[0].CommitSha != "abc123" {
		t.Errorf("round-trip mismatch: %+v", got[0])
	}

	// Re-save the same build with an advanced status → upsert, not dup.
	rec.Status = "failed"
	rec.ErrorMessage = "OOMKilled"
	if err := d.SaveBuildRecord(ctx, rec); err != nil {
		t.Fatalf("re-save: %v", err)
	}
	got, _ = d.ListBuildRecords(ctx, "refiner", "web", 0)
	if len(got) != 1 {
		t.Fatalf("after upsert got %d records, want 1", len(got))
	}
	if got[0].Status != "failed" || got[0].ErrorMessage != "OOMKilled" {
		t.Errorf("upsert didn't refresh: %+v", got[0])
	}
}

// TestBuildRecord_ScopedAndDeleted: records are service-scoped, and the
// per-service delete only removes that service's rows.
func TestBuildRecord_ScopedAndDeleted(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()

	for _, r := range []BuildRecord{
		{BuildName: "p-web-1", Project: "p", Service: "web", Status: "succeeded"},
		{BuildName: "p-web-2", Project: "p", Service: "web", Status: "succeeded"},
		{BuildName: "p-api-1", Project: "p", Service: "api", Status: "succeeded"},
	} {
		if err := d.SaveBuildRecord(ctx, r); err != nil {
			t.Fatalf("save %s: %v", r.BuildName, err)
		}
	}

	web, _ := d.ListBuildRecords(ctx, "p", "web", 0)
	if len(web) != 2 {
		t.Errorf("web records = %d, want 2", len(web))
	}
	api, _ := d.ListBuildRecords(ctx, "p", "api", 0)
	if len(api) != 1 {
		t.Errorf("api records = %d, want 1", len(api))
	}

	if err := d.DeleteBuildRecordsForService(ctx, "p", "web"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	web, _ = d.ListBuildRecords(ctx, "p", "web", 0)
	if len(web) != 0 {
		t.Errorf("after delete, web records = %d, want 0", len(web))
	}
	api, _ = d.ListBuildRecords(ctx, "p", "api", 0)
	if len(api) != 1 {
		t.Errorf("delete leaked into api: %d records, want 1", len(api))
	}
}

// The canvas fills in a service from here once its live CR is gone, so one
// that builds rarely has to survive any number of its siblings' builds.
func TestLatestProjectBuildRecords(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "BuildRecord"("buildName","project","service","branch","createdAt")
		SELECT 'p-web-' || g, 'p', 'web', CASE WHEN g % 2 = 0 THEN 'main' ELSE 'dev' END, now() - interval '1 day' + g * interval '1 second'
		  FROM generate_series(1, 150) g
		UNION ALL VALUES ('p-worker-1', 'p', 'worker', 'main', now() - interval '9 days'),
		                 ('p-worker-2', 'p', 'worker', 'main', now() - interval '8 days'),
		                 ('q-web-1', 'q', 'web', 'main', now())`); err != nil {
		t.Fatal(err)
	}
	got, err := d.LatestProjectBuildRecords(ctx, "p")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	names := []string{}
	for _, r := range got {
		names = append(names, r.BuildName)
	}
	if want := []string{"p-web-150", "p-web-149", "p-worker-2"}; !slices.Equal(names, want) {
		t.Errorf("got %v, want %v", names, want)
	}
	if none, err := d.LatestProjectBuildRecords(ctx, "empty"); err != nil || len(none) != 0 {
		t.Errorf("project without builds: %v, %v", none, err)
	}
}

func TestBuildRecord_BranchAndProjectDelete(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()

	for _, r := range []BuildRecord{
		{BuildName: "p-web-1", Project: "p", Service: "web", Branch: "feat/x", Status: "succeeded",
			PreviewEnv: "p-web-pr-7", PreviewPR: "7", TargetEnv: "staging"},
		{BuildName: "p-gone-1", Project: "p", Service: "gone", Branch: "main", Status: "succeeded"},
		{BuildName: "q-web-1", Project: "q", Service: "web", Branch: "main", Status: "succeeded"},
	} {
		if err := d.SaveBuildRecord(ctx, r); err != nil {
			t.Fatalf("save %s: %v", r.BuildName, err)
		}
	}
	if p, err := d.GetBuildProvenance(ctx, "p", "p-web-1"); err != nil || p.Branch != "feat/x" ||
		p.PreviewEnv == nil || *p.PreviewEnv != "p-web-pr-7" || p.PreviewPR != "7" || p.TargetEnv != "staging" {
		t.Errorf("provenance = %+v, %v", p, err)
	}
	if p, err := d.GetBuildProvenance(ctx, "p", "p-gone-1"); err != nil || p.PreviewEnv == nil || *p.PreviewEnv != "" {
		t.Errorf("push build: provenance = %+v, %v; want a known empty preview", p, err)
	}
	if p, err := d.GetBuildProvenance(ctx, "p", "missing"); err != nil || p != (BuildProvenance{}) {
		t.Errorf("missing record: provenance = %+v, %v; want zero, nil", p, err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO "BuildRecord"("buildName","project","branch") VALUES('p-old','p','main')`); err != nil {
		t.Fatal(err)
	}
	if p, err := d.GetBuildProvenance(ctx, "p", "p-old"); err != nil || p.PreviewEnv != nil {
		t.Errorf("record from before the column: provenance = %+v, %v; want unknown", p, err)
	}

	if err := d.DeleteBuildRecordsForProject(ctx, "p"); err != nil {
		t.Fatalf("delete project records: %v", err)
	}
	if err := d.DeleteBuildLogsForProject(ctx, "p"); err != nil {
		t.Fatalf("delete project logs: %v", err)
	}
	if left, _ := d.LatestProjectBuildRecords(ctx, "p"); len(left) != 0 {
		t.Errorf("project p still has %d records", len(left))
	}
	if other, _ := d.LatestProjectBuildRecords(ctx, "q"); len(other) != 1 {
		t.Errorf("project q has %d records, want 1", len(other))
	}
}

// TestBuildRecord_SucceededSince: only successful builds inside the
// window come back, across projects, newest first.
func TestBuildRecord_SucceededSince(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()

	for _, r := range []BuildRecord{
		{BuildName: "p1-web-old", Project: "p1", Service: "web", Status: "succeeded"},
		{BuildName: "p1-web-new", Project: "p1", Service: "web", Status: "succeeded"},
		{BuildName: "p2-api-new", Project: "p2", Service: "api", Status: "succeeded"},
		{BuildName: "p2-api-bad", Project: "p2", Service: "api", Status: "failed"},
	} {
		if err := d.SaveBuildRecord(ctx, r); err != nil {
			t.Fatalf("save %s: %v", r.BuildName, err)
		}
	}
	if _, err := d.ExecContext(ctx, `UPDATE "BuildRecord" SET "createdAt" = now() - interval '2 days' WHERE "buildName" = 'p1-web-old'`); err != nil {
		t.Fatalf("age row: %v", err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE "BuildRecord" SET "createdAt" = now() - interval '1 hour' WHERE "buildName" = 'p1-web-new'`); err != nil {
		t.Fatalf("age row: %v", err)
	}

	got, err := d.ListSucceededBuildRecordsSince(ctx, time.Now().Add(-24*time.Hour))
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	names := make([]string, 0, len(got))
	for _, r := range got {
		names = append(names, r.BuildName)
	}
	want := []string{"p2-api-new", "p1-web-new"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] {
		t.Fatalf("got %v, want %v", names, want)
	}
}

// A record from before "buildCheck" existed must read as unknown, not as
// "deployed something".
func TestBuildRecord_BuildCheck(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	yes, no := true, false
	for name, check := range map[string]*bool{"a-check": &yes, "b-deploy": &no, "c-old": nil} {
		r := BuildRecord{BuildName: name, Project: "p", Service: "web", Branch: name, Status: "failed", BuildCheck: check}
		if err := d.SaveBuildRecord(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Hour)
	fleet, err := d.ListBuildRecordsSince(ctx, since, "failed")
	if err != nil {
		t.Fatal(err)
	}
	latest, _, err := d.ListLatestUnsucceededBuilds(ctx, since)
	if err != nil {
		t.Fatal(err)
	}
	for _, recs := range [][]BuildRecord{fleet, latest} {
		got := map[string]string{}
		for _, r := range recs {
			got[r.BuildName] = "unknown"
			if r.BuildCheck != nil {
				got[r.BuildName] = map[bool]string{true: "check", false: "deploy"}[*r.BuildCheck]
			}
		}
		if len(got) != 3 || got["a-check"] != "check" || got["b-deploy"] != "deploy" || got["c-old"] != "unknown" {
			t.Errorf("got %v", got)
		}
	}
}
