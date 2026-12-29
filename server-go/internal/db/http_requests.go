package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// HTTPRequest is one stored request from the ingress access log.
type HTTPRequest struct {
	ID      int64     `json:"id"`
	Ts      time.Time `json:"ts"` // when the response finished
	Project string    `json:"project"`
	Service string    `json:"service"` // FQ, like LogLine.service
	Env     string    `json:"env"`
	Pod     string    `json:"-"` // the Traefik pod that served it
	Host    string    `json:"host"`
	Method  string    `json:"method"`
	Path    string    `json:"path"`
	Status  int       `json:"status"`
	// DurationMs is the time to the last byte.
	DurationMs int64 `json:"durationMs"`
	Bytes      int64 `json:"bytes"`
	// Sampled: a success kept as one of many, not a full record.
	Sampled bool `json:"sampled,omitempty"`
}

// httpRequestBatch keeps one INSERT under Postgres' parameter limit (12
// per row).
const httpRequestBatch = 1000

// InsertHTTPRequests stores all of rows or none, so the caller can retry.
func (d *LogDB) InsertHTTPRequests(ctx context.Context, rows []HTTPRequest) error {
	if len(rows) == 0 {
		return nil
	}
	tx, err := d.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("insert http requests: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for len(rows) > 0 {
		n := min(len(rows), httpRequestBatch)
		chunk := rows[:n]
		rows = rows[n:]
		var b strings.Builder
		b.WriteString(`INSERT INTO "HttpRequest" ("ts","project","service","env","pod","host","method","path","status","durationMs","bytes","sampled") VALUES `)
		args := make([]any, 0, n*12)
		for i, r := range chunk {
			if i > 0 {
				b.WriteByte(',')
			}
			p := i * 12
			fmt.Fprintf(&b, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d)", p+1, p+2, p+3, p+4, p+5, p+6, p+7, p+8, p+9, p+10, p+11, p+12)
			args = append(args, r.Ts.UTC(), r.Project, r.Service, r.Env, r.Pod, r.Host, r.Method, r.Path, r.Status, r.DurationMs, r.Bytes, r.Sampled)
		}
		if _, err := tx.ExecContext(ctx, b.String(), args...); err != nil {
			return fmt.Errorf("insert http requests: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("insert http requests: %w", err)
	}
	return nil
}

// LatestHTTPRequestTs is the newest request stored from a Traefik pod
// since a time; zero when there is none.
func (d *LogDB) LatestHTTPRequestTs(ctx context.Context, pod string, since time.Time) (time.Time, error) {
	var ts sql.NullTime
	err := d.QueryRowContext(ctx, `SELECT max("ts") FROM "HttpRequest" WHERE "ts" >= $2 AND "pod" = $1`, pod, since.UTC()).Scan(&ts)
	if err != nil {
		return time.Time{}, fmt.Errorf("latest http request: %w", err)
	}
	return ts.Time, nil
}

// StatusRange is an inclusive range of response codes.
type StatusRange struct{ Min, Max int }

// HTTPRequestQuery filters a request search. Project is required.
type HTTPRequestQuery struct {
	Project, Service, Env string
	Status                []StatusRange // any of; empty = all
	Method                string
	Path                  string // substring
	MinMs, MaxMs          int64  // 0 = unbounded
	Since, Until          time.Time
	Limit                 int
	BeforeID              int64 // the last row of the page before
}

// SearchHTTPRequests returns matching requests, newest first.
func (d *LogDB) SearchHTTPRequests(ctx context.Context, q HTTPRequestQuery) ([]HTTPRequest, error) {
	var b strings.Builder
	var args []any
	arg := func(v any) string {
		args = append(args, v)
		return fmt.Sprintf("$%d", len(args))
	}
	b.WriteString(`SELECT "id","ts","project","service","env","host","method","path","status","durationMs","bytes","sampled" FROM "HttpRequest" WHERE "project" = ` + arg(q.Project))
	if q.Service != "" {
		b.WriteString(` AND "service" = ` + arg(q.Service))
	}
	if q.Env != "" {
		b.WriteString(` AND "env" = ` + arg(q.Env))
	}
	if len(q.Status) > 0 {
		parts := make([]string, len(q.Status))
		for i, s := range q.Status {
			parts[i] = `"status" BETWEEN ` + arg(s.Min) + ` AND ` + arg(s.Max)
		}
		b.WriteString(` AND (` + strings.Join(parts, " OR ") + `)`)
	}
	if q.Method != "" {
		b.WriteString(` AND "method" = ` + arg(strings.ToUpper(q.Method)))
	}
	if q.Path != "" {
		b.WriteString(` AND strpos("path", ` + arg(q.Path) + `) > 0`)
	}
	if q.MinMs > 0 {
		b.WriteString(` AND "durationMs" >= ` + arg(q.MinMs))
	}
	if q.MaxMs > 0 {
		b.WriteString(` AND "durationMs" <= ` + arg(q.MaxMs))
	}
	if !q.Since.IsZero() {
		b.WriteString(` AND "ts" >= ` + arg(q.Since.UTC()))
	}
	if !q.Until.IsZero() {
		b.WriteString(` AND "ts" < ` + arg(q.Until.UTC()))
	}
	if q.BeforeID > 0 {
		// Pruning takes the oldest rows, so when the cursor's row is gone
		// everything after it is too.
		b.WriteString(` AND ("ts", "id") < (SELECT "ts", "id" FROM "HttpRequest" WHERE "id" = ` + arg(q.BeforeID) + `)`)
	}
	b.WriteString(` ORDER BY "ts" DESC, "id" DESC LIMIT ` + arg(ClampLogLimit(q.Limit)))

	out := []HTTPRequest{}
	err := d.withLogQueryTimeout(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, b.String(), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r HTTPRequest
			if err := rows.Scan(&r.ID, &r.Ts, &r.Project, &r.Service, &r.Env, &r.Host, &r.Method, &r.Path, &r.Status, &r.DurationMs, &r.Bytes, &r.Sampled); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("search http requests: %w", err)
	}
	return out, nil
}

// CountServerErrors counts an env's 5xx answers since start, by the start of
// the step (unix seconds) they fall in.
func (d *LogDB) CountServerErrors(ctx context.Context, project, service, env string, start time.Time, step time.Duration) (map[int64]int, error) {
	out := map[int64]int{}
	sec := int64(step.Seconds())
	if sec < 1 {
		return out, nil
	}
	err := d.withLogQueryTimeout(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `
			SELECT (FLOOR(EXTRACT(EPOCH FROM "ts") / $5) * $5)::bigint, COUNT(*)
			FROM "HttpRequest"
			WHERE "project" = $1 AND "service" = $2 AND "env" = $3 AND "ts" >= $4 AND "status" >= 500
			GROUP BY 1`, project, service, env, start.UTC(), sec)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var at int64
			var n int
			if err := rows.Scan(&at, &n); err != nil {
				return err
			}
			out[at] = n
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("count server errors: %w", err)
	}
	return out, nil
}

// HTTPRequestStorage returns the bytes the live rows hold and what one row
// costs, indexes included. The table doesn't shrink after a DELETE, so the
// on-disk size can't be what the budget compares against.
func (d *LogDB) HTTPRequestStorage(ctx context.Context) (live int64, perRow float64, err error) {
	var s LogStorageStats
	err = d.QueryRowContext(ctx, `
		SELECT pg_relation_size(c.oid), pg_indexes_size(c.oid), COALESCE(st.n_live_tup, 0),
		       (SELECT COALESCE(AVG(pg_column_size(h.*)), 0)::float8 FROM (SELECT * FROM "HttpRequest" ORDER BY "id" DESC LIMIT 1000) h)
		FROM pg_class c LEFT JOIN pg_stat_user_tables st ON st.relid = c.oid
		WHERE c.oid = to_regclass('"HttpRequest"')`).Scan(&s.HeapBytes, &s.IndexBytes, &s.LiveRows, &s.AvgRowBytes)
	if err != nil {
		return 0, 0, fmt.Errorf("http request storage: %w", err)
	}
	return s.LiveBytes(), s.BytesPerRow(), nil
}

// PruneOldestHTTPRequests deletes up to n of the oldest rows.
func (d *LogDB) PruneOldestHTTPRequests(ctx context.Context, n int) (int64, error) {
	if n <= 0 {
		return 0, nil
	}
	return d.pruneHTTPRequests(ctx, `SELECT "id" FROM "HttpRequest" ORDER BY "id" ASC LIMIT $1`, n)
}

// PruneHTTPRequestsOlderThan deletes up to n rows past retention.
func (d *LogDB) PruneHTTPRequestsOlderThan(ctx context.Context, before time.Time, n int) (int64, error) {
	return d.pruneHTTPRequests(ctx, `SELECT "id" FROM "HttpRequest" WHERE "ts" < $2 ORDER BY "ts" ASC LIMIT $1`, n, before.UTC())
}

func (d *LogDB) pruneHTTPRequests(ctx context.Context, pick string, args ...any) (int64, error) {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("prune http requests: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL statement_timeout = '2min'`); err != nil {
		return 0, fmt.Errorf("prune http requests: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM "HttpRequest" WHERE "id" IN (`+pick+`)`, args...)
	if err != nil {
		return 0, fmt.Errorf("prune http requests: %w", err)
	}
	deleted, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("prune http requests: %w", err)
	}
	return deleted, nil
}
