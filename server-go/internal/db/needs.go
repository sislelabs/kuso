package db

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// NeedsDismissal is one user's dismissal or snooze of a "Needs you" item.
type NeedsDismissal struct {
	ItemID  string
	Project string
	Episode string
	Until   *time.Time
}

// ListNeedsDismissals returns the user's dismissals.
func (d *DB) ListNeedsDismissals(ctx context.Context, userID string) ([]NeedsDismissal, error) {
	rows, err := d.QueryContext(ctx, `SELECT "itemId","project","episode","until" FROM "NeedsDismissal" WHERE "userId" = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("list needs dismissals: %w", err)
	}
	defer rows.Close()
	var out []NeedsDismissal
	for rows.Next() {
		var n NeedsDismissal
		var until sql.NullTime
		if err := rows.Scan(&n.ItemID, &n.Project, &n.Episode, &until); err != nil {
			return nil, fmt.Errorf("scan needs dismissal: %w", err)
		}
		if until.Valid {
			t := until.Time
			n.Until = &t
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SetNeedsDismissal stores (or replaces) one dismissal.
func (d *DB) SetNeedsDismissal(ctx context.Context, userID string, n NeedsDismissal) error {
	var until any
	if n.Until != nil {
		until = n.Until.UTC()
	}
	_, err := d.ExecContext(ctx, `
		INSERT INTO "NeedsDismissal" ("userId","itemId","project","episode","until")
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT ("userId","itemId") DO UPDATE SET "project" = EXCLUDED."project", "episode" = EXCLUDED."episode", "until" = EXCLUDED."until", "createdAt" = now()`,
		userID, n.ItemID, n.Project, n.Episode, until)
	if err != nil {
		return fmt.Errorf("set needs dismissal: %w", err)
	}
	return nil
}

// DeleteNeedsDismissals removes the user's dismissals of the given items.
func (d *DB) DeleteNeedsDismissals(ctx context.Context, userID string, itemIDs ...string) error {
	for _, id := range itemIDs {
		if _, err := d.ExecContext(ctx, `DELETE FROM "NeedsDismissal" WHERE "userId" = $1 AND "itemId" = $2`, userID, id); err != nil {
			return fmt.Errorf("delete needs dismissal: %w", err)
		}
	}
	return nil
}

// VolumeUsage is one hourly fill reading of a database volume.
type VolumeUsage struct {
	Namespace     string
	PVC           string
	Ts            time.Time
	Project       string
	Addon         string
	UsedBytes     int64
	CapacityBytes int64
}

// volumeUsageRetention covers the 7-day fit plus a margin.
const volumeUsageRetention = 14 * 24 * time.Hour

// InsertVolumeUsage records a reading in its hour's bucket (the first one
// wins). A reading that opens a new bucket also drops readings past the
// retention, so the prune runs once per volume per hour instead of on
// every health tick.
func (d *DB) InsertVolumeUsage(ctx context.Context, v VolumeUsage) error {
	_, err := d.ExecContext(ctx, `
		WITH ins AS (
			INSERT INTO "VolumeUsage" ("namespace","pvc","ts","project","addon","usedBytes","capacityBytes")
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING RETURNING 1
		)
		DELETE FROM "VolumeUsage" WHERE "ts" < $8 AND EXISTS (SELECT 1 FROM ins)`,
		v.Namespace, v.PVC, v.Ts.UTC().Truncate(time.Hour), v.Project, v.Addon, v.UsedBytes, v.CapacityBytes,
		time.Now().Add(-volumeUsageRetention).UTC())
	if err != nil {
		return fmt.Errorf("insert volume usage: %w", err)
	}
	return nil
}

// ListVolumeUsageSince returns every reading since, oldest first.
func (d *DB) ListVolumeUsageSince(ctx context.Context, since time.Time) ([]VolumeUsage, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "namespace","pvc","ts","project","addon","usedBytes","capacityBytes"
		FROM "VolumeUsage" WHERE "ts" >= $1 ORDER BY "ts" ASC`, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("list volume usage: %w", err)
	}
	defer rows.Close()
	var out []VolumeUsage
	for rows.Next() {
		var v VolumeUsage
		if err := rows.Scan(&v.Namespace, &v.PVC, &v.Ts, &v.Project, &v.Addon, &v.UsedBytes, &v.CapacityBytes); err != nil {
			return nil, fmt.Errorf("scan volume usage: %w", err)
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ListLatestUnsucceededBuilds returns the newest build record of each
// (project, service, branch) created since, where that build did not
// succeed. capped is true when there were more than fleetBuildRecordCap of
// them and some were left out. The cap applies after the filter: applied to
// every group it cut off whole projects by name.
func (d *DB) ListLatestUnsucceededBuilds(ctx context.Context, since time.Time) (recs []BuildRecord, capped bool, err error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "buildName","project","service","branch","commitSha","commitMessage",
		       "imageTag","status","errorMessage","createdAt",
		       COALESCE("previewEnv",''),"targetEnv","buildCheck"
		  FROM "BuildRecord" b
		 WHERE "createdAt" >= $1 AND "status" <> 'succeeded'
		   AND NOT EXISTS (SELECT 1 FROM "BuildRecord" n
		        WHERE n."project" = b."project" AND n."service" = b."service" AND n."branch" = b."branch"
		          AND (n."createdAt", n."buildName") > (b."createdAt", b."buildName"))
		 ORDER BY "project","service","branch"
		 LIMIT $2`, since.UTC(), fleetBuildRecordCap+1)
	if err != nil {
		return nil, false, fmt.Errorf("list latest build records: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r BuildRecord
		if err := rows.Scan(&r.BuildName, &r.Project, &r.Service, &r.Branch, &r.CommitSha, &r.CommitMessage,
			&r.ImageTag, &r.Status, &r.ErrorMessage, &r.CreatedAt, &r.PreviewEnv, &r.TargetEnv, &r.BuildCheck); err != nil {
			return nil, false, fmt.Errorf("scan latest build record: %w", err)
		}
		recs = append(recs, r)
	}
	if len(recs) > fleetBuildRecordCap {
		recs, capped = recs[:fleetBuildRecordCap], true
	}
	return recs, capped, rows.Err()
}

// ListNodeMetricsSince returns every node's samples since, oldest first.
func (d *DB) ListNodeMetricsSince(ctx context.Context, since time.Time) ([]NodeMetric, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "node","ts","memUsedBytes","memCapacityBytes","diskAvailBytes","diskCapacityBytes"
		FROM "NodeMetric" WHERE "ts" >= $1 ORDER BY "ts" ASC`, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("list node metrics: %w", err)
	}
	defer rows.Close()
	var out []NodeMetric
	for rows.Next() {
		var m NodeMetric
		if err := rows.Scan(&m.Node, &m.Ts, &m.MemUsedBytes, &m.MemCapacityBytes, &m.DiskAvailBytes, &m.DiskCapacityBytes); err != nil {
			return nil, fmt.Errorf("scan node metric: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
