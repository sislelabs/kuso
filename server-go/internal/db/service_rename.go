package db

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"
)

// RecordedRename is one row of "ServiceRename": From became To at At. From and
// To are short names.
type RecordedRename struct {
	ID           int64
	Project      string
	From, To     string
	At           time.Time
	HistoryMoved bool
}

// RecordServiceRename notes a rename whose rows still have to move. Renames
// after it are marked unfinished too: their rows may only now arrive under
// the name in between.
func (d *DB) RecordServiceRename(ctx context.Context, project, from, to string, at time.Time) (RecordedRename, error) {
	return recordServiceRename(ctx, d, project, from, to, at)
}

func recordServiceRename(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, project, from, to string, at time.Time) (RecordedRename, error) {
	r := RecordedRename{Project: project, From: from, To: to, At: at.UTC()}
	err := q.QueryRowContext(ctx, `
		WITH later AS (
			UPDATE "ServiceRename" SET "historyMoved"=false WHERE "project"=$1 AND "at">$4)
		INSERT INTO "ServiceRename" ("project","from","to","at") VALUES ($1,$2,$3,$4) RETURNING "id"`,
		project, from, to, r.At).Scan(&r.ID)
	if err != nil {
		return r, fmt.Errorf("record rename of %s/%s: %w", project, from, err)
	}
	return r, nil
}

// ListServiceRenames returns every known rename, oldest first.
func (d *DB) ListServiceRenames(ctx context.Context) ([]RecordedRename, error) {
	return d.queryRenames(ctx, `SELECT "id","project","from","to","at","historyMoved" FROM "ServiceRename" ORDER BY "at","id"`)
}

// ServiceRenamesSince returns the renames made at or after t, oldest first.
func (d *DB) ServiceRenamesSince(ctx context.Context, t time.Time) ([]RecordedRename, error) {
	return d.queryRenames(ctx, `SELECT "id","project","from","to","at","historyMoved" FROM "ServiceRename" WHERE "at">=$1 ORDER BY "at","id"`, t.UTC())
}

// UnrecordedServiceRenames are the renames only the revision history knows:
// those made before "ServiceRename" existed, or while it couldn't be written.
func (d *DB) UnrecordedServiceRenames(ctx context.Context) ([]RecordedRename, error) {
	return d.queryRenames(ctx, `
		SELECT 0, v."project", v."snapshot"->>'from', COALESCE(v."snapshot"->>'to', v."name"), v."createdAt", false
		  FROM "Revision" v
		 WHERE v."kind"='service' AND v."snapshot"->>'op'='service.rename' AND COALESCE(v."snapshot"->>'from','') <> ''
		   AND NOT EXISTS (SELECT 1 FROM "ServiceRename" r
		        WHERE r."project"=v."project" AND r."from"=v."snapshot"->>'from' AND r."to"=COALESCE(v."snapshot"->>'to', v."name")
		          AND r."at" BETWEEN v."createdAt" - INTERVAL '10 minutes' AND v."createdAt" + INTERVAL '10 minutes')
		 ORDER BY v."createdAt"`)
}

func (d *DB) queryRenames(ctx context.Context, q string, args ...any) ([]RecordedRename, error) {
	rows, err := d.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list service renames: %w", err)
	}
	defer rows.Close()
	var out []RecordedRename
	for rows.Next() {
		var r RecordedRename
		if err := rows.Scan(&r.ID, &r.Project, &r.From, &r.To, &r.At, &r.HistoryMoved); err != nil {
			return nil, fmt.Errorf("scan service rename: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkServiceHistoryMoved: nothing of r is left under the old name.
func (d *DB) MarkServiceHistoryMoved(ctx context.Context, id int64) error {
	if _, err := d.ExecContext(ctx, `UPDATE "ServiceRename" SET "historyMoved"=true WHERE "id"=$1`, id); err != nil {
		return fmt.Errorf("finish service rename %d: %w", id, err)
	}
	return nil
}

// staleServiceSettings are what a deleted service of the new name may have
// left; they would win over the renamed one's own. $3: when the new service
// was made.
var staleServiceSettings = []string{
	`DELETE FROM "VulnPolicy" WHERE "project"=$1 AND "service"=$2 AND "updatedAt"<$3`,
	`DELETE FROM "VulnIgnore" WHERE "scope"='service' AND "project"=$1 AND "service"=$2 AND "createdAt"<$3`,
	`DELETE FROM "StagedChange" WHERE "project"=$1 AND "service"=$2 AND "updatedAt"<$3`,
}

// RenameServiceHistory records that from became to at the given time and
// moves the small tables, all or nothing. made is when the service called to
// was created: a rename already recorded since then is this one, and nothing
// happens again.
func (d *DB) RenameServiceHistory(ctx context.Context, project, from, to string, made, at time.Time) error {
	fail := func(err error) error { return fmt.Errorf("move history of %s/%s to %s: %w", project, from, to, err) }
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	defer func() { _ = tx.Rollback() }()
	// Two servers finishing one rename take turns.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "service-rename:"+project); err != nil {
		return fail(err)
	}
	var known bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM "ServiceRename" WHERE "project"=$1 AND "from"=$2 AND "to"=$3 AND "at">=$4)`,
		project, from, to, earlier(made, at).UTC()).Scan(&known); err != nil {
		return fail(err)
	}
	if known {
		return nil
	}
	// An earlier rename finished late must not touch what the service has
	// under its present name.
	if !at.Before(made) {
		for _, q := range staleServiceSettings {
			if _, err := tx.ExecContext(ctx, q, project, to, made.UTC()); err != nil {
				return fail(err)
			}
		}
	}
	r, err := recordServiceRename(ctx, tx, project, from, to, at)
	if err != nil {
		return err
	}
	if err := moveServiceRows(ctx, tx, r, at, slices.Concat(serviceHistoryMoves, serviceSettingsMoves)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	return nil
}

// serviceHistoryMoves are the small tables. r holds the rename: the short
// names (was, now), the same as "<project>-<service>" (wasfq, nowfq) and
// until, the moment the old name may belong to another service. A row whose
// key the new name already has stays out of the update; where that can
// happen for history, the delete that follows drops it.
var serviceHistoryMoves = []string{
	// The image stays in the repository it was pushed to.
	`UPDATE "BuildRecord" t SET "service"=now, "builtAs"=CASE WHEN "builtAs"='' THEN was ELSE "builtAs" END FROM r
	  WHERE t."project"=proj AND "service"=was AND "createdAt"<until`,
	`UPDATE "BuildLog" t SET "service"=now FROM r WHERE t."project"=proj AND "service"=was AND "createdAt"<until`,

	`UPDATE "DeployVerdict" t SET "service"=now, "envName"=nowfq || substr("envName", length(wasfq)+1) FROM r
	  WHERE t."project"=proj AND "service"=was AND "servingSince"<until AND starts_with("envName", wasfq || '-')
	    AND NOT EXISTS (SELECT 1 FROM "DeployVerdict" n WHERE n."namespace"=t."namespace"
	        AND n."envName"=nowfq || substr(t."envName", length(wasfq)+1) AND n."servingSince"=t."servingSince")`,
	`UPDATE "ReleaseRehearsal" t SET "service"=now, "env"=nowfq || substr("env", length(wasfq)+1) FROM r
	  WHERE t."project"=proj AND "service"=was AND "createdAt"<until AND starts_with("env", wasfq || '-')
	    AND "status" NOT IN ('pending','running')`,

	`UPDATE "ServiceUsage" t SET "service"=now, "env"=nowfq || substr("env", length(wasfq)+1) FROM r
	  WHERE t."project"=proj AND "service"=was AND "ts"<until AND starts_with("env", wasfq || '-')
	    AND NOT EXISTS (SELECT 1 FROM "ServiceUsage" n WHERE n."project"=proj AND n."service"=now
	        AND n."env"=nowfq || substr(t."env", length(wasfq)+1) AND n."ts"=t."ts")`,
	`DELETE FROM "ServiceUsage" t USING r WHERE t."project"=proj AND "service"=was AND "ts"<until`,

	// A service's changes are filed under its name, an environment's under
	// "<service>-<env>" with the service named in the snapshot, which undo
	// reads. An earlier rename is filed under the name it led to: "to" keeps
	// that name once the row moves on.
	`UPDATE "Revision" t SET "name"=now, "snapshot"=CASE
	    WHEN t."snapshot"->>'op'='service.rename' AND t."snapshot"->>'to' IS NULL THEN jsonb_set(t."snapshot",'{to}',to_jsonb(was))
	    ELSE t."snapshot" END
	  FROM r WHERE t."project"=proj AND t."kind"='service' AND t."name"=was AND t."createdAt"<until`,
	`UPDATE "Revision" t SET "name"=now || substr(t."name", length(was)+1), "snapshot"=jsonb_set(
	    CASE WHEN t."snapshot"#>>'{before,service}'=was THEN jsonb_set(t."snapshot",'{before,service}',to_jsonb(now)) ELSE t."snapshot" END,
	    '{service}',to_jsonb(now))
	  FROM r WHERE t."project"=proj AND t."kind"='environment' AND t."snapshot"->>'service'=was
	    AND starts_with(t."name", was || '-') AND t."createdAt"<until`,

	`UPDATE "EnvHint" t SET "service"=nowfq FROM r WHERE t."project"=proj AND "service"=wasfq AND "lastSeen"<until
	    AND NOT EXISTS (SELECT 1 FROM "EnvHint" n WHERE n."project"=proj AND n."service"=nowfq AND n."name"=t."name")`,
	`DELETE FROM "EnvHint" t USING r WHERE t."project"=proj AND "service"=wasfq AND "lastSeen"<until`,
}

// serviceSettingsMoves are what someone decided about the service, kept
// outside its spec. They go along only as the rename happens: a decision
// left under a name used months ago says nothing about the service today.
var serviceSettingsMoves = []string{
	`UPDATE "StagedChange" t SET "service"=now FROM r WHERE t."project"=proj AND "service"=was AND "updatedAt"<until
	    AND NOT EXISTS (SELECT 1 FROM "StagedChange" n WHERE n."project"=proj AND n."service"=now AND n."userId"=t."userId")`,
	`UPDATE "VulnPolicy" t SET "service"=now FROM r WHERE t."project"=proj AND "service"=was AND "updatedAt"<until
	    AND NOT EXISTS (SELECT 1 FROM "VulnPolicy" n WHERE n."project"=proj AND n."service"=now)`,
	`UPDATE "VulnIgnore" t SET "service"=now FROM r
	  WHERE "scope"='service' AND t."project"=proj AND "service"=was AND "createdAt"<until`,
	`UPDATE "AlertRule" t SET "service"=CASE WHEN "service"=was THEN now ELSE nowfq END FROM r
	  WHERE t."project"=proj AND "service" IN (was,wasfq) AND "createdAt"<until`,
}

// resolvedMarksMove takes the "resolved" marks of errors along with them.
const resolvedMarksMove = `UPDATE "Setting" t SET key='errors.resolved:' || proj || ':' || nowfq FROM r
	  WHERE key='errors.resolved:' || proj || ':' || wasfq AND "updatedAt"<until
	    AND NOT EXISTS (SELECT 1 FROM "Setting" n WHERE n.key='errors.resolved:' || proj || ':' || nowfq)`

const renameCTE = `WITH r(proj, was, now, wasfq, nowfq, until) AS (
	VALUES ($1::text, $2::text, $3::text, $1::text || '-' || $2::text, $1::text || '-' || $3::text, $4::timestamptz)) `

// serviceHistoryBulk are the tables that can hold millions of rows, moved
// serviceMoveBatch at a time so no lock and no transaction lasts. They name
// the service "<project>-<service>".
var serviceHistoryBulk = []string{"ErrorEvent", "HttpRequest", "LogLine"}

const serviceMoveBatch = 2000

// MoveServiceHistory puts what kuso recorded for r.From before until under
// r.To. Safe to repeat.
func (d *DB) MoveServiceHistory(ctx context.Context, r RecordedRename, until time.Time) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move service history: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := moveServiceRows(ctx, tx, r, until, serviceHistoryMoves); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("move history of %s/%s: %w", r.Project, r.From, err)
	}
	return nil
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func moveServiceRows(ctx context.Context, tx *Tx, r RecordedRename, until time.Time, moves []string) error {
	for _, q := range slices.Concat(moves, []string{resolvedMarksMove}) {
		if _, err := tx.ExecContext(ctx, renameCTE+q, r.Project, r.From, r.To, until.UTC()); err != nil {
			return fmt.Errorf("move history of %s/%s: %w", r.Project, r.From, err)
		}
	}
	return nil
}

// MoveServiceLines does the same for logs, requests and errors.
func (d *DB) MoveServiceLines(ctx context.Context, r RecordedRename, until time.Time) error {
	for _, table := range serviceHistoryBulk {
		for {
			res, err := d.ExecContext(ctx, `UPDATE "`+table+`" SET "service"=$3
				WHERE "project"=$1 AND "service"=$2 AND "ts"<$4 AND "id" = ANY(ARRAY(
					SELECT "id" FROM "`+table+`" WHERE "project"=$1 AND "service"=$2 AND "ts"<$4 LIMIT $5))`,
				r.Project, r.Project+"-"+r.From, r.Project+"-"+r.To, until.UTC(), serviceMoveBatch)
			n, err := affected(res, err)
			if err != nil {
				return fmt.Errorf("move %s of %s/%s: %w", table, r.Project, r.From, err)
			}
			if n == 0 {
				break
			}
		}
	}
	return nil
}

func affected(res sql.Result, err error) (int64, error) {
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
