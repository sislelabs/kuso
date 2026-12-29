package db

import (
	"context"
	"testing"
)

// A project deleted and re-created under the same name must not inherit
// the old one's alert rules, logs, error events or uptime state.
func TestPurgeProjectState(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `INSERT INTO "User" ("id","username","email","password","updatedAt") VALUES ('purge-u','purge-u','purge-u','h',now()) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"purge-doomed", "purge-keep"} {
		for _, q := range []string{
			`INSERT INTO "AlertRule" ("id","name","kind","project") VALUES ($1 || '-rule', 'r', 'log_match', $1)`,
			`INSERT INTO "LogLine" ("ts","pod","project","line") VALUES (now(), 'pod', $1, 'l')`,
			`INSERT INTO "HttpRequest" ("ts","project","service","host","method","path","status","durationMs") VALUES (now(), $1, 's', 'h', 'GET', '/', 200, 1)`,
			`INSERT INTO "ErrorEvent" ("project","service","fingerprint","message","ts") VALUES ($1, 's', 'f', 'm', now())`,
			`INSERT INTO "UptimeState" ("namespace","env","project","service") VALUES ('kuso', $1 || '-env', $1, 's')`,
			`INSERT INTO "DeployVerdict" ("namespace","envName","project","service","env","deployedAt","servingSince","windowEndsAt","state") VALUES ('kuso', $1 || '-env', $1, 's', 'production', now(), now(), now(), 'baseline')`,
			`INSERT INTO "EnvHint" ("project","service","name","lastSeen") VALUES ($1, 's', 'FOO', now())`,
			`INSERT INTO "VulnPolicy" ("project","service","mode") VALUES ($1, 's', 'off')`,
			`INSERT INTO "VulnIgnore" ("scope","project","service","vulnId","reason") VALUES ('service', $1, 's', 'CVE-1', 'r')`,
			`INSERT INTO "VulnImage" ("digest","imageRef","ownerKind","project","service") VALUES ('sha256:x', 'r', 'service', $1, 's')`,
			`INSERT INTO "VulnNotified" ("ownerKey","vulnId") VALUES ('service:' || $1 || '/s', 'CVE-1')`,
			`INSERT INTO "ChangeRequest" ("id","project","method","path","route","summary","requestedBy","expiresAt") VALUES ($1 || '-cr', $1, 'POST', '/x', 'POST /x', 's', 'u', now())`,
			`INSERT INTO "TrashItem" ("id","kind","project","name","namespace","purgeAt") VALUES ($1 || '-bin', 'service', $1, 'web', 'kuso', now())`,
			`INSERT INTO "StagedChange" ("project","service","userId","data") VALUES ($1, 's', 'u', '{}')`,
			`INSERT INTO "NotificationEvent" ("type","title","body","severity","project") VALUES ('build.failed', 't', 'b', 'error', $1)`,
			`INSERT INTO "PreviewReview" ("id","project","prNumber","token") VALUES ($1 || '-pr', $1, 7, $1 || '-token')`,
			`INSERT INTO "NeedsDismissal" ("userId","itemId","project") VALUES ('purge-u', $1 || '-item', $1)`,
			`INSERT INTO "UserProjectPref" ("userId","project","starred") VALUES ('purge-u', $1, true)`,
			`INSERT INTO "PreRestoreSnapshot" ("project","addon","since","job","restoredKey") VALUES ($1, 'db', now(), 'j', 'k')`,
			`INSERT INTO "RestoreTest" ("project","addon","namespace","key","status") VALUES ($1, 'db', 'kuso', 'k', 'passed')`,
			`INSERT INTO "ProjectMetric" ("project","ts") VALUES ($1, now())`,
			`INSERT INTO "ServiceUsage" ("project","service","env","ts","cpuMilli","memBytes","pods") VALUES ($1, 's', 'production', now(), 1, 1, 1)`,
			`INSERT INTO "ServiceRename" ("project","from","to","at") VALUES ($1, 'a', 'b', now())`,
			`INSERT INTO "VolumeUsage" ("namespace","pvc","ts","project","usedBytes","capacityBytes") VALUES ('kuso', $1 || '-pvc', now(), $1, 1, 1)`,
			`INSERT INTO "ReleaseRehearsal" ("project","service","env","namespace","image","imageSpec","status","cleaned") VALUES ($1, 's', $1 || '-env', 'kuso', 'i', '{}', 'passed', true)`,
		} {
			if _, err := d.ExecContext(ctx, q, p); err != nil {
				t.Fatalf("seed %s: %v", p, err)
			}
		}
	}
	t.Cleanup(func() { _ = d.PurgeProjectState(ctx, "purge-keep") })

	if err := d.PurgeProjectState(ctx, "purge-doomed"); err != nil {
		t.Fatalf("PurgeProjectState: %v", err)
	}
	// What a purge leaves in place, or has another deleter for.
	elsewhere := map[string]string{
		"Revision":                "kept; reads leave out what is older than the project",
		"Incident":                "kept; the platform's history, for instance admins",
		"BuildRecord":             "DeleteBuildRecordsForProject",
		"BuildLog":                "DeleteBuildLogsForProject",
		"ProjectGrant":            "RemoveProjectGrantsForProject",
		"InviteProject":           "RemoveProjectGrantsForProject",
		"ProjectNotificationMute": "ClearProjectNotificationMute",
	}
	for _, table := range projectTables(t, d) {
		if elsewhere[table] != "" {
			continue
		}
		var doomed, kept int
		if err := d.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE "project"='purge-doomed'), count(*) FILTER (WHERE "project"='purge-keep') FROM "`+table+`"`).Scan(&doomed, &kept); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if doomed != 0 || kept != 1 {
			t.Errorf("%s: doomed=%d kept=%d, want 0/1; seed it here and purge it, or say above why it stays", table, doomed, kept)
		}
	}
	var left []string
	rows, err := d.QueryContext(ctx, `SELECT "ownerKey" FROM "VulnNotified"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		_ = rows.Scan(&k)
		left = append(left, k)
	}
	if len(left) != 1 || left[0] != "service:purge-keep/s" {
		t.Errorf("VulnNotified left = %v, want only purge-keep's", left)
	}
}

// projectTables lists every table with a project column.
func projectTables(t *testing.T, d *DB) []string {
	t.Helper()
	rows, err := d.QueryContext(t.Context(), `SELECT table_name FROM information_schema.columns WHERE table_schema='public' AND lower(column_name)='project' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if len(out) < 20 {
		t.Fatalf("only %d tables with a project column: %v", len(out), out)
	}
	return out
}
