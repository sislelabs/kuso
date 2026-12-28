package db

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ServiceUsage is one five-minute CPU/memory bucket for a service env.
type ServiceUsage struct {
	Project  string
	Service  string
	Env      string
	Ts       time.Time
	CPUMilli int32
	MemBytes int64
	Pods     int32
}

// serviceUsageBatch keeps one INSERT's parameter count well under
// Postgres' 65535 limit (7 per row).
const serviceUsageBatch = 500

// SaveServiceUsage inserts buckets, skipping any another replica
// already wrote. The rows go in key order: two replicas save the same buckets
// at once, and inserting them in different orders deadlocks.
func (d *DB) SaveServiceUsage(ctx context.Context, rows []ServiceUsage) error {
	rows = slices.Clone(rows)
	slices.SortFunc(rows, func(a, b ServiceUsage) int {
		return cmp.Or(a.Ts.Compare(b.Ts), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Service, b.Service), cmp.Compare(a.Env, b.Env))
	})
	for len(rows) > 0 {
		n := min(len(rows), serviceUsageBatch)
		chunk := rows[:n]
		rows = rows[n:]
		var b strings.Builder
		b.WriteString(`INSERT INTO "ServiceUsage" ("project","service","env","ts","cpuMilli","memBytes","pods") VALUES `)
		args := make([]any, 0, n*7)
		for i, r := range chunk {
			if i > 0 {
				b.WriteByte(',')
			}
			p := i * 7
			fmt.Fprintf(&b, "($%d,$%d,$%d,$%d,$%d,$%d,$%d)", p+1, p+2, p+3, p+4, p+5, p+6, p+7)
			args = append(args, r.Project, r.Service, r.Env, r.Ts.UTC(), r.CPUMilli, r.MemBytes, r.Pods)
		}
		b.WriteString(` ON CONFLICT DO NOTHING`)
		if _, err := d.ExecContext(ctx, b.String(), args...); err != nil {
			return fmt.Errorf("save service usage: %w", err)
		}
	}
	return nil
}

// ListServiceUsageSince returns every bucket at or after since, oldest
// first.
func (d *DB) ListServiceUsageSince(ctx context.Context, since time.Time) ([]ServiceUsage, error) {
	var out []ServiceUsage
	err := d.EachServiceUsageSince(ctx, since, func(r ServiceUsage) { out = append(out, r) })
	return out, err
}

// EachServiceUsageSince calls fn with every bucket at or after since,
// oldest first, without holding them all: a day of a big fleet is
// hundreds of thousands of rows.
func (d *DB) EachServiceUsageSince(ctx context.Context, since time.Time, fn func(ServiceUsage)) error {
	rows, err := d.QueryContext(ctx, `
		SELECT "project","service","env","ts","cpuMilli","memBytes","pods"
		  FROM "ServiceUsage"
		 WHERE "ts" >= $1
		 ORDER BY "ts"`, since.UTC())
	if err != nil {
		return fmt.Errorf("list service usage: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var r ServiceUsage
		if err := rows.Scan(&r.Project, &r.Service, &r.Env, &r.Ts, &r.CPUMilli, &r.MemBytes, &r.Pods); err != nil {
			return fmt.Errorf("scan service usage: %w", err)
		}
		fn(r)
	}
	return rows.Err()
}

// ServiceUsageFor returns one service env's buckets at or after since,
// oldest first.
func (d *DB) ServiceUsageFor(ctx context.Context, project, service, env string, since time.Time) ([]ServiceUsage, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT "project","service","env","ts","cpuMilli","memBytes","pods"
		  FROM "ServiceUsage"
		 WHERE "project" = $1 AND "service" = $2 AND "env" = $3 AND "ts" >= $4
		 ORDER BY "ts"`, project, service, env, since.UTC())
	if err != nil {
		return nil, fmt.Errorf("service usage for %s/%s/%s: %w", project, service, env, err)
	}
	defer rows.Close()
	var out []ServiceUsage
	for rows.Next() {
		var r ServiceUsage
		if err := rows.Scan(&r.Project, &r.Service, &r.Env, &r.Ts, &r.CPUMilli, &r.MemBytes, &r.Pods); err != nil {
			return nil, fmt.Errorf("scan service usage: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// PruneServiceUsageOlderThan deletes buckets before the cutoff.
func (d *DB) PruneServiceUsageOlderThan(ctx context.Context, before time.Time) (int64, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "ServiceUsage" WHERE "ts" < $1`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("prune service usage: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
