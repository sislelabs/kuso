// ErrorEvent is the row written by the Sentry-style error scanner.
// Every occurrence of an error line in a pod log lands here; the
// API endpoint groups by fingerprint to show "this error happened
// 47 times since 09:00, last seen 12:31" without scanning the raw
// log every request.

package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"
)

// ErrorEvent is one occurrence of a captured error.
type ErrorEvent struct {
	ID          int64
	Project     string
	Service     string
	Env         string
	Pod         string
	Fingerprint string
	Message     string
	RawLine     string
	Ts          time.Time
	CreatedAt   time.Time
	// Count is the occurrences this row stands for, and LastLogID the
	// newest LogLine among them. Used by RecordErrors.
	Count     int64
	LastLogID int64
}

// ErrorGroup is the aggregated shape returned to the UI.
type ErrorGroup struct {
	Fingerprint string    `json:"fingerprint"`
	Message     string    `json:"message"`
	Count       int64     `json:"count"`
	FirstSeen   time.Time `json:"firstSeen"`
	LastSeen    time.Time `json:"lastSeen"`
	SampleLine  string    `json:"sampleLine"`
	SampleEnv   string    `json:"sampleEnv,omitempty"`
	SamplePod   string    `json:"samplePod,omitempty"`
	// ResolvedAt is set by the errors handler when someone resolved the
	// group; not a column.
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
}

// Build and release-hook output that the error scanner stored before it
// skipped non-runtime pods (see errorscan/source.go). Every reader below
// excludes legacy rows matching either pattern, passed as query parameters
// (legacyClean). Both are valid Go RE2 and Postgres ARE.
const (
	// BuildkitStepPattern matches buildctl's plain progress output
	// ("#5 ERROR: …"), which no runtime logger prints.
	BuildkitStepPattern = `^#[0-9]+ `
	// ReleasePodPattern matches a release-hook Job pod name,
	// <env>-release-<tag>-<sha256[:8]>-<pod suffix>.
	ReleasePodPattern = `-release-[a-z0-9-]+-[0-9a-f]{8}-[a-z0-9]{5}$`
)

// hideSplitContinuation drops rows the error scanner wrote before it
// grouped multi-line errors: a continuation line (indented frame, "at …")
// or a sibling line from the same write ("… line one" / "… line two")
// that became its own group, or a "Traceback (most recent call last):"
// cut off from the ERROR line before it and titled "Python traceback
// (exception line not captured)" (errorscan's fallback title). A row is
// such a split when an earlier row from the same pod, with another fingerprint, sits just before it. The
// sibling test mirrors errorscan's rule (same millisecond, a shared
// prefix of at least 16 bytes and half the shorter first line). Every
// reader below applies it to the row aliased e, so counts agree.
//
// OFFSET 0 keeps it a per-row probe of the (project, service, ts) index.
// Without it the planner may turn it into a hash anti-join on pod alone,
// which is quadratic in the errors per pod.
const hideSplitContinuation = `NOT EXISTS (
		SELECT 1 FROM "ErrorEvent" sib
		 WHERE sib.project = e.project AND sib.service = e.service AND sib.pod = e.pod
		   AND sib.ts < e.ts AND sib.ts >= e.ts - interval '100 milliseconds'
		   AND sib.fingerprint <> e.fingerprint
		   AND (e."rawLine" ~ '^(\s|at\s|Traceback \(most recent call last\):?\s*$)'
		        OR (e."rawLine" ~ '^Traceback \(most recent call last\)' AND e.message = 'Python traceback (exception line not captured)')
		        OR (sib.ts >= e.ts - interval '1 millisecond'
		            AND length(split_part(e."rawLine", E'\n', 1)) >= 16
		            AND left(sib."rawLine", greatest(16, least(length(split_part(sib."rawLine", E'\n', 1)), length(split_part(e."rawLine", E'\n', 1))) / 2))
		              = left(e."rawLine", greatest(16, least(length(split_part(sib."rawLine", E'\n', 1)), length(split_part(e."rawLine", E'\n', 1))) / 2))))
		 OFFSET 0)`

// legacyClean keeps every row RecordErrors wrote, which the scanner has
// already filtered and grouped, and applies the two checks above to the
// older rows (NULL minute). They cost a probe per row: over a looping
// error's rows that was the whole query budget. $1 and $2 in it are the
// placeholders of BuildkitStepPattern and ReleasePodPattern.
func legacyClean(buildkit, releasePod string) string {
	return `(e."minute" IS NOT NULL OR (NOT (e."rawLine" ~ ` + buildkit + ` OR e.pod ~ ` + releasePod + `) AND ` + hideSplitContinuation + `))`
}

// RecordErrors folds the events into their minute rows and saves the
// scanner's watermarks in one transaction, so a crash neither loses nor
// repeats them. The events must have distinct keys (project, service, env,
// pod, fingerprint, minute of Ts).
func (d *DB) RecordErrors(ctx context.Context, events []ErrorEvent, watermarks map[string]int64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("RecordErrors: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if len(events) > 0 {
		cols := [7][]string{}
		ts := make([]string, len(events))
		counts := make([]int64, len(events))
		ids := make([]int64, len(events))
		for i, e := range events {
			for c, v := range []string{e.Project, e.Service, e.Env, e.Pod, e.Fingerprint, e.Message, e.RawLine} {
				cols[c] = append(cols[c], v)
			}
			ts[i] = e.Ts.UTC().Format(time.RFC3339Nano)
			counts[i] = max(e.Count, 1)
			ids[i] = e.LastLogID
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO "ErrorEvent" AS cur
			    ("project","service","env","pod","fingerprint","message","rawLine","ts","count","lastLogId","minute")
			SELECT u.p, u.s, u.e, u.pod, u.fp, u.m, u.raw, u.ts, u.n, u.id, date_trunc('minute', u.ts)
			FROM unnest($1::text[], $2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::timestamptz[], $9::int[], $10::bigint[])
			     AS u(p, s, e, pod, fp, m, raw, ts, n, id)
			ON CONFLICT ("project","service","env","pod","fingerprint","minute") WHERE "minute" IS NOT NULL
			DO UPDATE SET "count" = cur."count" + EXCLUDED."count",
			              "ts" = GREATEST(cur."ts", EXCLUDED."ts"),
			              "rawLine" = EXCLUDED."rawLine",
			              "lastLogId" = GREATEST(cur."lastLogId", EXCLUDED."lastLogId")`,
			pq.Array(cols[0]), pq.Array(cols[1]), pq.Array(cols[2]), pq.Array(cols[3]), pq.Array(cols[4]), pq.Array(cols[5]), pq.Array(cols[6]),
			pq.Array(ts), pq.Array(counts), pq.Array(ids),
		); err != nil {
			return fmt.Errorf("RecordErrors: %w", err)
		}
	}
	for k, v := range watermarks {
		if _, err := tx.ExecContext(ctx, saveWatermarkSQL, k, v, time.Now().UTC()); err != nil {
			return fmt.Errorf("RecordErrors watermark: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("RecordErrors: %w", err)
	}
	return nil
}

// ErrorEventStorage is ErrorEvent's live bytes and bytes per row, for the
// log byte budget.
func (d *LogDB) ErrorEventStorage(ctx context.Context) (live int64, perRow float64, err error) {
	var s LogStorageStats
	err = d.QueryRowContext(ctx, `
		SELECT pg_relation_size(c.oid), pg_indexes_size(c.oid), COALESCE(st.n_live_tup, 0),
		       (SELECT COALESCE(AVG(pg_column_size(h.*)), 0)::float8 FROM (SELECT * FROM "ErrorEvent" ORDER BY "id" DESC LIMIT 1000) h)
		FROM pg_class c LEFT JOIN pg_stat_user_tables st ON st.relid = c.oid
		WHERE c.oid = to_regclass('"ErrorEvent"')`).Scan(&s.HeapBytes, &s.IndexBytes, &s.LiveRows, &s.AvgRowBytes)
	if err != nil {
		return 0, 0, fmt.Errorf("error event storage: %w", err)
	}
	return s.LiveBytes(), s.BytesPerRow(), nil
}

// PruneOldestErrorEvents deletes up to n of the oldest rows.
func (d *LogDB) PruneOldestErrorEvents(ctx context.Context, n int) (int64, error) {
	if n <= 0 {
		return 0, nil
	}
	res, err := d.ExecContext(ctx, `DELETE FROM "ErrorEvent" WHERE id IN (SELECT id FROM "ErrorEvent" ORDER BY id ASC LIMIT $1)`, n)
	if err != nil {
		return 0, fmt.Errorf("prune error events: %w", err)
	}
	return res.RowsAffected()
}

// InsertErrorEvent appends one occurrence row in the layout the scanner
// wrote before RecordErrors. Only tests still write it.
func (d *DB) InsertErrorEvent(ctx context.Context, e ErrorEvent) error {
	_, err := d.ExecContext(ctx, `
		INSERT INTO "ErrorEvent"
		    ("project","service","env","pod","fingerprint","message","rawLine","ts")
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		e.Project, e.Service, e.Env, e.Pod, e.Fingerprint, e.Message, e.RawLine, e.Ts.UTC(),
	)
	if err != nil {
		return fmt.Errorf("InsertErrorEvent: %w", err)
	}
	return nil
}

// ListErrorGroups returns aggregated groups for (project, service)
// within the lookback window. Newest-first by lastSeen. offset skips
// that many groups (offset paging for the errors endpoint); negative
// offsets are treated as 0.
//
// The aggregation runs server-side to keep the wire payload small;
// a chatty 1000-error-per-minute service would otherwise return
// 60k rows for a 1-hour view.
//
// The limit clamp allows up to 201 (not 200): the HTTP handler
// over-fetches one row past its own 200-cap to detect truncation
// exactly instead of guessing from a full page.
// env, when non-empty, restricts to one environment (the pod's
// kuso.sislelabs.com/env label, e.g. "production") before grouping, so a
// group's count and sample come from that env only.
func (d *DB) ListErrorGroups(ctx context.Context, project, service, env string, since time.Time, limit, offset int) ([]ErrorGroup, error) {
	if limit <= 0 || limit > 201 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := d.QueryContext(ctx, `
		SELECT fingerprint,
		       MIN(message) AS message,
		       SUM("count") AS occurrences,
		       MIN(ts) AS first_seen,
		       MAX(ts) AS last_seen,
		       (SELECT "rawLine" FROM "ErrorEvent" e2
		         WHERE e2.project = e.project
		           AND e2.service = e.service
		           AND e2.fingerprint = e.fingerprint
		           AND ($6 = '' OR e2.env = $6)
		           AND (e2."minute" IS NOT NULL OR NOT (e2."rawLine" ~ $7 OR e2.pod ~ $8))
		         ORDER BY ts DESC LIMIT 1) AS sample_line,
		       (SELECT env FROM "ErrorEvent" e3
		         WHERE e3.project = e.project
		           AND e3.service = e.service
		           AND e3.fingerprint = e.fingerprint
		           AND ($6 = '' OR e3.env = $6)
		           AND (e3."minute" IS NOT NULL OR NOT (e3."rawLine" ~ $7 OR e3.pod ~ $8))
		         ORDER BY ts DESC LIMIT 1) AS sample_env,
		       (SELECT pod FROM "ErrorEvent" e4
		         WHERE e4.project = e.project
		           AND e4.service = e.service
		           AND e4.fingerprint = e.fingerprint
		           AND ($6 = '' OR e4.env = $6)
		           AND (e4."minute" IS NOT NULL OR NOT (e4."rawLine" ~ $7 OR e4.pod ~ $8))
		         ORDER BY ts DESC LIMIT 1) AS sample_pod
		FROM "ErrorEvent" e
		WHERE project = $1 AND service = $2 AND ts >= $3
		  AND ($6 = '' OR env = $6)
		  AND `+legacyClean("$7", "$8")+`
		GROUP BY project, service, fingerprint
		ORDER BY last_seen DESC
		LIMIT $4 OFFSET $5`,
		project, service, since.UTC(), limit, offset, env, BuildkitStepPattern, ReleasePodPattern,
	)
	if err != nil {
		return nil, fmt.Errorf("ListErrorGroups: %w", err)
	}
	defer rows.Close()
	out := []ErrorGroup{}
	for rows.Next() {
		var g ErrorGroup
		var first, last sql.NullTime
		if err := rows.Scan(&g.Fingerprint, &g.Message, &g.Count, &first, &last,
			&g.SampleLine, &g.SampleEnv, &g.SamplePod); err != nil {
			return nil, fmt.Errorf("scan ErrorGroup: %w", err)
		}
		if first.Valid {
			g.FirstSeen = first.Time
		}
		if last.Valid {
			g.LastSeen = last.Time
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// ScannerWatermark returns the last LogLine.id processed by the
// error scanner. Returns 0 + nil error when the scanner hasn't run
// yet (so the first tick scans from id 0 forward, picking up the
// freshest few hundred lines).
func (d *DB) ScannerWatermark(ctx context.Context, key string) (int64, error) {
	var v int64
	err := d.QueryRowContext(ctx,
		`SELECT value FROM "ErrorScannerState" WHERE key = $1`, key,
	).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("ScannerWatermark: %w", err)
	}
	return v, nil
}

const saveWatermarkSQL = `
	INSERT INTO "ErrorScannerState" (key, value, "updatedAt")
	VALUES ($1, $2, $3)
	ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, "updatedAt" = EXCLUDED."updatedAt"`

// SaveScannerWatermark upserts the watermark.
func (d *DB) SaveScannerWatermark(ctx context.Context, key string, value int64) error {
	_, err := d.ExecContext(ctx, saveWatermarkSQL, key, value, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("SaveScannerWatermark: %w", err)
	}
	return nil
}

// PruneErrorEvents drops rows older than `before`. Called from the
// daily cleanup goroutine.
func (d *DB) PruneErrorEvents(ctx context.Context, before time.Time) (int, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM "ErrorEvent" WHERE ts < $1`, before.UTC())
	if err != nil {
		return 0, fmt.Errorf("PruneErrorEvents: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ErrorOccurrence is one captured event of a fingerprint.
type ErrorOccurrence struct {
	Ts      time.Time `json:"ts"`
	Env     string    `json:"env,omitempty"`
	Pod     string    `json:"pod,omitempty"`
	RawLine string    `json:"rawLine"`
}

// ErrorGroupDetail backs the expanded row in the Errors tab: a count
// histogram over the window plus the newest occurrences.
type ErrorGroupDetail struct {
	Fingerprint   string            `json:"fingerprint"`
	BucketSeconds int64             `json:"bucketSeconds"`
	Buckets       [][2]int64        `json:"buckets"` // [unixSeconds, count], only non-empty buckets
	Occurrences   []ErrorOccurrence `json:"occurrences"`
}

// GetErrorGroupDetail returns the histogram + latest `limit` occurrences
// of one fingerprint since `since`. bucket is clamped to >= 60s. Uses
// the (project, service, fingerprint) index.
func (d *DB) GetErrorGroupDetail(ctx context.Context, project, service, env, fingerprint string, since time.Time, bucket time.Duration, limit int) (*ErrorGroupDetail, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	b := int64(bucket / time.Second)
	if b < 60 {
		b = 60
	}
	out := &ErrorGroupDetail{Fingerprint: fingerprint, BucketSeconds: b, Buckets: [][2]int64{}, Occurrences: []ErrorOccurrence{}}

	rows, err := d.QueryContext(ctx, `
		SELECT (floor(extract(epoch FROM ts) / $6) * $6)::bigint AS bucket, SUM("count")
		FROM "ErrorEvent" e
		WHERE project = $1 AND service = $2 AND fingerprint = $3 AND ts >= $4
		  AND ($5 = '' OR env = $5)
		  AND `+legacyClean("$7", "$8")+`
		GROUP BY bucket
		ORDER BY bucket`,
		project, service, fingerprint, since.UTC(), env, b, BuildkitStepPattern, ReleasePodPattern,
	)
	if err != nil {
		return nil, fmt.Errorf("GetErrorGroupDetail buckets: %w", err)
	}
	for rows.Next() {
		var p [2]int64
		if err := rows.Scan(&p[0], &p[1]); err != nil {
			rows.Close()
			return nil, fmt.Errorf("GetErrorGroupDetail scan bucket: %w", err)
		}
		out.Buckets = append(out.Buckets, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("GetErrorGroupDetail buckets: %w", err)
	}

	occ, err := d.QueryContext(ctx, `
		SELECT ts, env, pod, "rawLine"
		FROM "ErrorEvent" e
		WHERE project = $1 AND service = $2 AND fingerprint = $3 AND ts >= $4
		  AND ($5 = '' OR env = $5)
		  AND `+legacyClean("$7", "$8")+`
		ORDER BY ts DESC
		LIMIT $6`,
		project, service, fingerprint, since.UTC(), env, limit, BuildkitStepPattern, ReleasePodPattern,
	)
	if err != nil {
		return nil, fmt.Errorf("GetErrorGroupDetail occurrences: %w", err)
	}
	defer occ.Close()
	for occ.Next() {
		var o ErrorOccurrence
		if err := occ.Scan(&o.Ts, &o.Env, &o.Pod, &o.RawLine); err != nil {
			return nil, fmt.Errorf("GetErrorGroupDetail scan occurrence: %w", err)
		}
		out.Occurrences = append(out.Occurrences, o)
	}
	return out, occ.Err()
}

// ServiceErrorSummary is one service's error rollup over a window.
type ServiceErrorSummary struct {
	Project     string    `json:"project"`
	Service     string    `json:"service"`
	Occurrences int64     `json:"occurrences"`
	Groups      int64     `json:"groups"`
	LastSeen    time.Time `json:"lastSeen"`
}

// SummarizeErrors returns per-service error counts for whole projects in
// one query, so the canvas and the home page don't fan out one
// ListErrorGroups call per service. Service is the stored FQ
// `<project>-<service>` name. Services with no errors in the window are
// absent. env, when non-empty, restricts to one environment like
// ListErrorGroups.
//
// bornAt optionally maps project → FQ service name → the moment its
// current incarnation was created; that service's events from before it
// are skipped, so a re-created name doesn't inherit the old one's errors.
func (d *DB) SummarizeErrors(ctx context.Context, projects []string, env string, since time.Time, bornAt map[string]map[string]time.Time) ([]ServiceErrorSummary, error) {
	var bornProjects, bornServices, births []string
	for p, services := range bornAt {
		for n, t := range services {
			if !t.IsZero() {
				bornProjects = append(bornProjects, p)
				bornServices = append(bornServices, n)
				births = append(births, t.UTC().Format(time.RFC3339Nano))
			}
		}
	}
	rows, err := d.QueryContext(ctx, `
		SELECT e.project, e.service, SUM("count"), COUNT(DISTINCT fingerprint), MAX(ts)
		FROM "ErrorEvent" e
		LEFT JOIN unnest($6::text[], $7::text[], $8::timestamptz[]) AS b(proj, svc, born) ON b.proj = e.project AND b.svc = e.service
		WHERE e.project = ANY($1) AND e.service <> '' AND ts >= $2 AND ($3 = '' OR env = $3)
		  AND (b.born IS NULL OR ts >= b.born)
		  AND `+legacyClean("$4", "$5")+`
		GROUP BY e.project, e.service
		ORDER BY e.project, e.service`,
		pq.Array(projects), since.UTC(), env, BuildkitStepPattern, ReleasePodPattern,
		pq.Array(bornProjects), pq.Array(bornServices), pq.Array(births),
	)
	if err != nil {
		return nil, fmt.Errorf("SummarizeErrors: %w", err)
	}
	defer rows.Close()
	out := []ServiceErrorSummary{}
	for rows.Next() {
		var s ServiceErrorSummary
		var last sql.NullTime
		if err := rows.Scan(&s.Project, &s.Service, &s.Occurrences, &s.Groups, &last); err != nil {
			return nil, fmt.Errorf("scan ServiceErrorSummary: %w", err)
		}
		if last.Valid {
			s.LastSeen = last.Time
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ErrorEventKey is the slice of an ErrorEvent the fingerprint rewrite reads.
type ErrorEventKey struct {
	ID          int64
	Fingerprint string
	Message     string
	RawLine     string
}

// MaxErrorEventID is the newest ErrorEvent id (0 when empty).
func (d *DB) MaxErrorEventID(ctx context.Context) (int64, error) {
	var id int64
	if err := d.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM "ErrorEvent"`).Scan(&id); err != nil {
		return 0, fmt.Errorf("MaxErrorEventID: %w", err)
	}
	return id, nil
}

// ListErrorEventKeys pages ErrorEvent rows with afterID < id <= upTo.
func (d *DB) ListErrorEventKeys(ctx context.Context, afterID, upTo int64, limit int) ([]ErrorEventKey, error) {
	rows, err := d.QueryContext(ctx, `
		SELECT id, fingerprint, message, "rawLine"
		FROM "ErrorEvent"
		WHERE id > $1 AND id <= $2
		ORDER BY id
		LIMIT $3`, afterID, upTo, limit)
	if err != nil {
		return nil, fmt.Errorf("ListErrorEventKeys: %w", err)
	}
	defer rows.Close()
	out := []ErrorEventKey{}
	for rows.Next() {
		var k ErrorEventKey
		if err := rows.Scan(&k.ID, &k.Fingerprint, &k.Message, &k.RawLine); err != nil {
			return nil, fmt.Errorf("scan ErrorEventKey: %w", err)
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// SetErrorEventFingerprint rewrites one row's fingerprint and message. A
// minute row whose new key is already taken keeps its old fingerprint.
func (d *DB) SetErrorEventFingerprint(ctx context.Context, id int64, fingerprint, message string) error {
	if _, err := d.ExecContext(ctx,
		`UPDATE "ErrorEvent" e SET fingerprint = $2, message = $3 WHERE id = $1 AND NOT EXISTS (
			SELECT 1 FROM "ErrorEvent" o WHERE o.id <> e.id AND o.project = e.project AND o.service = e.service
			   AND o.env = e.env AND o.pod = e.pod AND o.fingerprint = $2 AND o."minute" = e."minute")`,
		id, fingerprint, message); err != nil {
		return fmt.Errorf("SetErrorEventFingerprint: %w", err)
	}
	return nil
}

// ErrorEventRecorded reports whether the chain starting at LogLine logID is
// already stored: folded into its minute row, or as a row of its own from
// before rows were folded. The scanner asks it about the lines a previous
// process may have recorded before it stopped.
func (d *DB) ErrorEventRecorded(ctx context.Context, e ErrorEvent, logID int64) (bool, error) {
	var ok bool
	err := d.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM "ErrorEvent"
		 WHERE project = $1 AND service = $2 AND pod = $4 AND fingerprint = $5
		   AND (("minute" IS NULL AND ts = $3)
		        OR (env = $6 AND "minute" = date_trunc('minute', $3::timestamptz) AND "lastLogId" >= $7)))`,
		e.Project, e.Service, e.Ts.UTC(), e.Pod, e.Fingerprint, e.Env, logID).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("ErrorEventRecorded: %w", err)
	}
	return ok, nil
}
