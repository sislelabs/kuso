// Per-project resource samples + rollup. Mirrors the NodeMetric /
// cost_rollup pair but keyed on project name instead of node — see
// internal/projectmetrics/sampler.go for the writer side.
//
// Why a separate table from NodeMetric: a single project can span
// multiple nodes, and a single node hosts pods from every project.
// Re-deriving project totals from NodeMetric + a pod-count snapshot
// is lossy (the snapshot doesn't tell you per-project CPU); writing
// a per-project sample at every tick is honest, cheap (30 day × 288
// samples × N projects = small), and lets the UI render attribution
// without inferring it.

package db

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"
)

// ProjectMetric is one sample of a project's aggregate pod usage at a
// point in time. Sum across every pod labelled
// kuso.sislelabs.com/project=<this>. memBytes is the working-set
// reported by metrics-server; podCount is the count of pods that
// contributed (so a project with 0 pods this tick still writes a
// zero-row, keeping "project exists but is sleeping" distinguishable
// from "project never existed").
type ProjectMetric struct {
	Project  string    `json:"project"`
	Ts       time.Time `json:"ts"`
	CPUMilli int64     `json:"cpuMilli"`
	MemBytes int64     `json:"memBytes"`
	PodCount int       `json:"podCount"`
}

// InsertProjectMetric writes one sample. Zero values are fine — a
// project with no running pods this tick still emits a row so the UI
// can distinguish "sampler ran, found nothing" from "sampler hasn't
// run yet".
func (d *DB) InsertProjectMetric(ctx context.Context, m ProjectMetric) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO "ProjectMetric"
		  ("project","ts","cpuMilli","memBytes","podCount")
		VALUES ($1,$2,$3,$4,$5)`,
		m.Project, m.Ts.UTC(),
		m.CPUMilli, m.MemBytes, m.PodCount,
	)
	if err != nil {
		return fmt.Errorf("insert project metric: %w", err)
	}
	return nil
}

// PruneProjectMetricsOlderThan deletes samples older than `before`.
// Same retention semantics as NodeMetric — the sampler piggy-backs a
// prune call on every tick so the table stays bounded.
func (d *DB) PruneProjectMetricsOlderThan(ctx context.Context, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "ProjectMetric" WHERE "ts" < $1`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune project metrics: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ProjectCostDay is one project's CPU·hours + GB·hours on one
// calendar day. Same math as CostRollupDay: SUM(cpuMilli) × (5/60).
type ProjectCostDay struct {
	Project       string    `json:"project"`
	Day           time.Time `json:"day"`
	CPUMilliHours int64     `json:"cpuMilliHours"`
	MemGBHours    float64   `json:"memGBHours"`
	SampleCount   int       `json:"sampleCount"`
	// The day's summed samples, which the totals add up.
	cpuMilli int64
	memBytes float64
}

// ProjectCostRollup returns per-(project, day) usage. Used for trend
// charts on the rewritten /settings/usage page. Each day is grouped on its
// own: grouping the whole window by day sorts every sample on disk.
func (d *DB) ProjectCostRollup(ctx context.Context, days int) ([]ProjectCostDay, error) {
	if days <= 0 || days > 365 {
		days = 30
	}
	since := time.Now().UTC().AddDate(0, 0, -days).Truncate(24 * time.Hour)
	rows, err := d.QueryContext(ctx, `
		SELECT m."project", d.day, m.cpu, m.mem, m.n
		FROM generate_series(date_trunc('day', $1::timestamptz), now() + interval '1 day', interval '1 day') d(day)
		CROSS JOIN LATERAL (
			SELECT "project", SUM("cpuMilli")::BIGINT AS cpu, SUM("memBytes")::FLOAT AS mem, COUNT(*) AS n
			FROM "ProjectMetric"
			WHERE "ts" >= GREATEST(d.day, $1::timestamptz) AND "ts" < d.day + interval '1 day'
			GROUP BY "project"
		) m
		ORDER BY d.day, m."project"
	`, since)
	if err != nil {
		return nil, fmt.Errorf("project cost rollup: %w", err)
	}
	defer rows.Close()
	out := make([]ProjectCostDay, 0, days*4)
	for rows.Next() {
		var r ProjectCostDay
		if err := rows.Scan(&r.Project, &r.Day, &r.cpuMilli, &r.memBytes, &r.SampleCount); err != nil {
			return nil, fmt.Errorf("scan project cost row: %w", err)
		}
		r.CPUMilliHours, r.MemGBHours = sampleHours(r.cpuMilli, r.memBytes)
		out = append(out, r)
	}
	return out, rows.Err()
}

// sampleHours turns sums over 5-minute samples (12 an hour) into CPU
// milli-hours, to the nearest with a half rounded down, and GB-hours.
func sampleHours(cpuMilli int64, memBytes float64) (int64, float64) {
	return (cpuMilli + 5) / 12, memBytes / 1e9 / 12
}

// ProjectCostTotal is the rolled-up total across the window for one
// project. Drives the "top spenders by project" table — the most
// useful thing the new /settings/usage shows.
type ProjectCostTotal struct {
	Project       string  `json:"project"`
	CPUMilliHours int64   `json:"cpuMilliHours"`
	MemGBHours    float64 `json:"memGBHours"`
	Days          int     `json:"days"`
}

// ProjectCostTotals collapses the days of a rollup into per-project totals,
// ordered most-expensive first. It adds up the samples, not the days'
// rounded hours.
func ProjectCostTotals(daily []ProjectCostDay, days int) []ProjectCostTotal {
	sums := map[string]*ProjectCostDay{}
	for _, r := range daily {
		s := sums[r.Project]
		if s == nil {
			s = &ProjectCostDay{}
			sums[r.Project] = s
		}
		s.cpuMilli += r.cpuMilli
		s.memBytes += r.memBytes
	}
	out := make([]ProjectCostTotal, 0, len(sums))
	for project, s := range sums {
		t := ProjectCostTotal{Project: project, Days: days}
		t.CPUMilliHours, t.MemGBHours = sampleHours(s.cpuMilli, s.memBytes)
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b ProjectCostTotal) int {
		return cmp.Or(cmp.Compare(b.CPUMilliHours, a.CPUMilliHours), cmp.Compare(a.Project, b.Project))
	})
	return out
}
