package db

import (
	"context"
	"slices"
	"testing"
	"time"
)

func TestMoveServiceHistory(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := d.ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	t.Cleanup(func() {
		_ = d.PurgeProjectState(ctx, "mv")
		_ = d.DeleteBuildRecordsForProject(ctx, "mv")
		_ = d.DeleteBuildLogsForProject(ctx, "mv")
	})
	// One row from before the rename and one from the service that took the
	// name after it, in every table that keeps a service's past.
	for _, ts := range []time.Time{at.Add(-time.Hour), at.Add(time.Hour)} {
		id := ts.Format("150405")
		exec(`INSERT INTO "BuildRecord"("buildName","project","service","imageTag","status","createdAt") VALUES ('mv-b-'||$1::text,'mv','api','t','succeeded',$2)`, id, ts)
		exec(`INSERT INTO "BuildLog"("buildName","project","service","createdAt") VALUES ('mv-b-'||$1::text,'mv','api',$2)`, id, ts)
		exec(`INSERT INTO "DeployVerdict"("namespace","envName","project","service","env","deployedAt","servingSince","windowEndsAt","state") VALUES ('kuso','mv-api-production','mv','api','production',$1,$1,$1,'healthy')`, ts)
		exec(`INSERT INTO "ReleaseRehearsal"("project","service","env","namespace","image","imageSpec","status","createdAt") VALUES ('mv','api','mv-api-production','kuso','i','{}','passed',$1)`, ts)
		exec(`INSERT INTO "ServiceUsage"("project","service","env","ts","cpuMilli","memBytes","pods") VALUES ('mv','api','mv-api-production',$1,1,1,1)`, ts)
		exec(`INSERT INTO "ErrorEvent"("project","service","fingerprint","message","ts") VALUES ('mv','mv-api','f','m',$1)`, ts)
		exec(`INSERT INTO "LogLine"("ts","pod","project","service","line") VALUES ($1,'p','mv','mv-api','l')`, ts)
		exec(`INSERT INTO "HttpRequest"("ts","project","service","host","method","path","status","durationMs") VALUES ($1,'mv','mv-api','h','GET','/',500,1)`, ts)
	}
	// Both names were sampled while the pods overlapped.
	exec(`INSERT INTO "ServiceUsage"("project","service","env","ts","cpuMilli","memBytes","pods") VALUES ('mv','site','mv-site-production',$1,2,2,1)`, at.Add(-time.Hour))
	exec(`INSERT INTO "VulnPolicy"("project","service","mode","updatedAt") VALUES ('mv','api','off',$1)`, at.Add(-time.Hour))
	exec(`INSERT INTO "AlertRule"("id","name","kind","project","service","createdAt") VALUES ('mv-1','r','log_match','mv','mv-api',$1)`, at.Add(-time.Hour))

	// Left by an earlier service that was called site.
	exec(`INSERT INTO "VulnPolicy"("project","service","mode","updatedAt") VALUES ('mv','site','block',$1)`, at.Add(-2*time.Hour))
	// The second call is a retry by a server that didn't learn it worked.
	made := at.Add(-time.Minute)
	for i := range 2 {
		if err := d.RenameServiceHistory(ctx, "mv", "api", "site", made, at.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	var r RecordedRename
	all, err := d.ListServiceRenames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range all {
		if x.Project == "mv" {
			if r.ID != 0 {
				t.Error("one rename was recorded twice")
			}
			r = x
		}
	}
	for range 2 { // safe to repeat
		if err := d.MoveServiceHistory(ctx, r, at); err != nil {
			t.Fatal(err)
		}
		if err := d.MoveServiceLines(ctx, r, at); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table, service string) (n int) {
		t.Helper()
		if err := d.QueryRowContext(ctx, `SELECT count(*) FROM "`+table+`" WHERE "project"='mv' AND "service"=$1`, service).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for table, prefix := range map[string]string{"BuildRecord": "", "BuildLog": "", "DeployVerdict": "", "ReleaseRehearsal": "", "ServiceUsage": "", "ErrorEvent": "mv-", "LogLine": "mv-", "HttpRequest": "mv-"} {
		if was, now := count(table, prefix+"api"), count(table, prefix+"site"); was != 1 || now != 1 {
			t.Errorf("%s: %d rows under the old name and %d under the new, want 1 and 1", table, was, now)
		}
	}
	if count("VulnPolicy", "site") != 1 || count("AlertRule", "mv-site") != 1 {
		t.Error("the vulnerability policy and alert rule didn't follow the service")
	}
	var mode string
	if err := d.QueryRowContext(ctx, `SELECT "mode" FROM "VulnPolicy" WHERE "project"='mv' AND "service"='site'`).Scan(&mode); err != nil || mode != "off" {
		t.Errorf("policy = %q %v, want the renamed service's own", mode, err)
	}
	var env string
	if err := d.QueryRowContext(ctx, `SELECT "envName" FROM "DeployVerdict" WHERE "project"='mv' AND "service"='site'`).Scan(&env); err != nil || env != "mv-site-production" {
		t.Errorf("verdict env = %q, %v", env, err)
	}

	// The image didn't move, and a poller that still has the old name
	// doesn't take the record back.
	check := true
	moved := "mv-b-" + at.Add(-time.Hour).Format("150405")
	if err := d.SaveBuildRecord(ctx, BuildRecord{BuildName: moved, Project: "mv", Service: "api", ImageTag: "t", Status: "succeeded", Branch: "dev", PreviewEnv: "pr-1", TargetEnv: "staging", BuildCheck: &check}); err != nil {
		t.Fatal(err)
	}
	svc, _, _, ok, err := d.GetBuildImage(ctx, "mv", moved)
	p, perr := d.GetBuildProvenance(ctx, "mv", moved)
	if err != nil || perr != nil || !ok || svc != "site" || p.BuiltAs != "api" {
		t.Errorf("moved build: service %q built as %q (%v %v)", svc, p.BuiltAs, err, perr)
	}
	// Retention needs both the old repository and what the build was for.
	for _, project := range []string{"mv", ""} {
		images, err := d.ListArchivedImages(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(images, func(a ArchivedImage) bool { return a.BuildName == moved })
		if i < 0 {
			t.Fatalf("moved build not listed for project %q", project)
		}
		got := images[i]
		got.CreatedAt = time.Time{}
		want := ArchivedImage{BuildName: moved, Project: "mv", Service: "site", BuiltAs: "api", ImageTag: "t", Status: "succeeded",
			Branch: "dev", PreviewEnv: "pr-1", TargetEnv: "staging", BuildCheck: true}
		if got != want {
			t.Errorf("archived image = %+v, want %+v", got, want)
		}
	}
}

func TestUnrecordedServiceRenames(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_ = d.PurgeProjectState(ctx, "unrec")
		_, _ = d.ExecContext(ctx, `DELETE FROM "Revision" WHERE "project"='unrec'`)
	})
	at := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	if err := d.InsertRevision(ctx, Revision{Project: "unrec", Kind: "service", Name: "site", Snapshot: []byte(`{"op":"service.rename","from":"api"}`), CreatedAt: at}); err != nil {
		t.Fatal(err)
	}
	mine := func() (out []RecordedRename) {
		t.Helper()
		all, err := d.UnrecordedServiceRenames(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range all {
			if r.Project == "unrec" {
				out = append(out, r)
			}
		}
		return out
	}
	got := mine()
	if len(got) != 1 || got[0].From != "api" || got[0].To != "site" || !got[0].At.Equal(at) {
		t.Fatalf("unrecorded = %+v", got)
	}
	if _, err := d.RecordServiceRename(ctx, "unrec", "api", "site", at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := mine(); len(got) != 0 {
		t.Fatalf("a recorded rename is listed again: %+v", got)
	}
}

// Only the rename that made the service may decide about its settings: not
// one known from history alone, and not an earlier one finished late.
func TestServiceSettingsFollowOnlyTheirOwnRename(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	t.Cleanup(func() { _ = d.PurgeProjectState(ctx, "set") })
	now := time.Now().UTC().Truncate(time.Second)
	policy := func(service string) (mode string) {
		t.Helper()
		_ = d.QueryRowContext(ctx, `SELECT "mode" FROM "VulnPolicy" WHERE "project"='set' AND "service"=$1`, service).Scan(&mode)
		return mode
	}
	put := func(service, mode string, at time.Time) {
		t.Helper()
		if _, err := d.ExecContext(ctx, `INSERT INTO "VulnPolicy"("project","service","mode","updatedAt") VALUES ('set',$1,$2,$3)`, service, mode, at); err != nil {
			t.Fatal(err)
		}
	}
	put("old", "off", now.Add(-48*time.Hour))
	r, err := d.RecordServiceRename(ctx, "set", "old", "new", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.MoveServiceHistory(ctx, r, now); err != nil {
		t.Fatal(err)
	}
	if got := policy("new"); got != "" {
		t.Errorf("a rename from yesterday brought policy %q back", got)
	}

	// a became b, whose history is still waiting, and b became c.
	put("b", "block", now.Add(-time.Hour))
	made := now.Add(-time.Minute)
	if err := d.RenameServiceHistory(ctx, "set", "b", "c", made, now); err != nil {
		t.Fatal(err)
	}
	if err := d.RenameServiceHistory(ctx, "set", "a", "c", made, now.Add(-30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := policy("c"); got != "block" {
		t.Errorf("policy after finishing the earlier rename = %q, want block", got)
	}
}

// A service's changes and its environments' follow it through two renames,
// still undoable under the new name; a later service of the old name keeps
// its own.
func TestRenameMovesRevisions(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	put := func(kind, name, snapshot string, when time.Time) {
		t.Helper()
		if err := d.InsertRevision(ctx, Revision{Project: "rv", Kind: kind, Name: name, Summary: name, Snapshot: []byte(snapshot), CreatedAt: when}); err != nil {
			t.Fatal(err)
		}
	}
	put("service", "api", `{"op":"service.patch"}`, at.Add(-3*time.Hour))
	put("environment", "api-staging", `{"op":"env.overrides","service":"api","env":"staging","before":{"op":"env.overrides","service":"api","env":"staging"}}`, at.Add(-3*time.Hour))
	// Another service's, whose name only starts the same.
	put("environment", "api-v2-production", `{"op":"env.overrides","service":"api-v2","env":"production"}`, at.Add(-3*time.Hour))
	if err := d.RenameServiceHistory(ctx, "rv", "api", "site", at.Add(-2*time.Hour), at.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	put("service", "site", `{"op":"service.rename","informational":true,"from":"api"}`, at.Add(-2*time.Hour))
	put("service", "api", `{"op":"service.create"}`, at.Add(-time.Hour))
	if err := d.RenameServiceHistory(ctx, "rv", "site", "shop", at, at); err != nil {
		t.Fatal(err)
	}
	put("service", "shop", `{"op":"service.rename","informational":true,"from":"site"}`, at)

	names := func(kind, name string) (out []string) {
		t.Helper()
		revs, err := d.ListRevisions(ctx, "rv", kind, name, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range revs {
			out = append(out, r.Summary)
		}
		return out
	}
	if got := names("service", "shop"); !slices.Equal(got, []string{"shop", "site", "api"}) {
		t.Errorf("history of shop = %v, want its own rename, the one before and the first patch", got)
	}
	if got := names("service", "api"); !slices.Equal(got, []string{"api"}) {
		t.Errorf("history of the new api = %v, want only its create", got)
	}
	if got := names("service", "site"); len(got) != 0 {
		t.Errorf("left under site: %v", got)
	}
	envs, err := d.ListRevisions(ctx, "rv", "environment", "shop-staging", 50)
	if err != nil || len(envs) != 1 {
		t.Fatalf("history of shop-staging = %+v, %v", envs, err)
	}
	var service, before string
	if err := d.QueryRowContext(ctx, `SELECT "snapshot"->>'service', "snapshot"#>>'{before,service}' FROM "Revision" WHERE "id"=$1`, envs[0].ID).Scan(&service, &before); err != nil || service != "shop" || before != "shop" {
		t.Errorf("the environment's snapshot names service %q (before: %q), %v; undo needs shop", service, before, err)
	}
	if got := names("environment", "api-v2-production"); len(got) != 1 {
		t.Errorf("history of api-v2's environment = %v", got)
	}
	// The first rename is still known as api to site, and recorded.
	unrecorded, err := d.UnrecordedServiceRenames(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range unrecorded {
		if r.Project == "rv" {
			t.Errorf("a recorded rename reads as unrecorded: %+v", r)
		}
	}
}
