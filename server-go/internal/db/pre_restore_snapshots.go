package db

import (
	"context"
	"fmt"
	"time"
)

// PreRestoreSnapshot is one row of "PreRestoreSnapshot" (see schema.sql).
type PreRestoreSnapshot struct {
	Project     string
	Addon       string // CR name
	Since       time.Time
	Job         string
	RestoredKey string
	RestoredBy  string
}

// preRestoreSnapshotKeep outlives any backup retention a person would set;
// a row whose dump was pruned marks nothing.
const preRestoreSnapshotKeep = 400 * 24 * time.Hour

// RecordPreRestoreSnapshot stores s and drops the addon's rows older than
// preRestoreSnapshotKeep.
func (d *DB) RecordPreRestoreSnapshot(ctx context.Context, s PreRestoreSnapshot) error {
	if _, err := d.ExecContext(ctx, `
		INSERT INTO "PreRestoreSnapshot" ("project","addon","since","job","restoredKey","restoredBy")
		VALUES ($1,$2,$3,$4,$5,$6)`,
		s.Project, s.Addon, s.Since.UTC(), s.Job, s.RestoredKey, s.RestoredBy); err != nil {
		return fmt.Errorf("record pre-restore snapshot: %w", err)
	}
	if _, err := d.ExecContext(ctx, `
		DELETE FROM "PreRestoreSnapshot" WHERE "project" = $1 AND "addon" = $2 AND "since" < $3`,
		s.Project, s.Addon, time.Now().Add(-preRestoreSnapshotKeep).UTC()); err != nil {
		return fmt.Errorf("prune pre-restore snapshots: %w", err)
	}
	return nil
}

// ListPreRestoreSnapshots returns the addon's rows, oldest first.
func (d *DB) ListPreRestoreSnapshots(ctx context.Context, project, addon string) ([]PreRestoreSnapshot, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "project","addon","since","job","restoredKey","restoredBy"
		FROM "PreRestoreSnapshot" WHERE "project" = $1 AND "addon" = $2 ORDER BY "since"`, project, addon)
	if err != nil {
		return nil, fmt.Errorf("list pre-restore snapshots: %w", err)
	}
	defer rows.Close()
	var out []PreRestoreSnapshot
	for rows.Next() {
		var s PreRestoreSnapshot
		if err := rows.Scan(&s.Project, &s.Addon, &s.Since, &s.Job, &s.RestoredKey, &s.RestoredBy); err != nil {
			return nil, fmt.Errorf("scan pre-restore snapshot: %w", err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
