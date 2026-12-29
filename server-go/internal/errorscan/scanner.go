// Package errorscan walks LogLine rows looking for error patterns
// and writes one ErrorEvent row per pod, error and minute. Runs as a singleton
// goroutine in kuso-server (R4 compliant — uses workerCtx so a
// SIGTERM gives it time to flush).
//
// Why not "just grep the logs at query time": pattern-matching 14
// days of LogLine on every dashboard render burns CPU + I/O the
// alert engine and the log-search handler also need. Pre-aggregating
// at write time costs ~1ms per matched line and the dashboard reads
// from an indexed table.
//
// Fingerprint scheme: take the first ~200 chars of the matched
// message, lowercase, strip numbers, hex, UUIDs, IP-like dotted
// segments, and quoted strings. SHA256 the result and keep 16 hex
// chars. Two hits with different request IDs but the same code path
// collapse to the same fingerprint.

package errorscan

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"kuso/server/internal/db"
	"kuso/server/internal/metrics"
	"kuso/server/internal/serverstate"
)

// patterns is the list of regexes that flag a log line as an error.
// Order matters — the first match wins. Keeping the list small +
// case-insensitive so we don't burn CPU on every line.
var errorPatterns = []*regexp.Regexp{
	// Generic ERROR / FATAL keywords (logging frameworks). Delimited by
	// whitespace or punctuation rather than \b: a "." or "/" also counts
	// as a word boundary, so the bot-probe path /manager.php/error.php
	// matched. Must stay first — matchesAnyPattern skips it on lines
	// with an explicit info/debug level.
	regexp.MustCompile(`(?i)(?:^|[\s\[\("'=:|,{])(?:ERROR|FATAL|SEVERE|PANIC)(?:$|[\s\]\)"':,|}])`),
	// nginx / syslog fatal levels, bracketed ("2026/11/09 12:00:00 [emerg]
	// 1#1: bind() failed"). Bracketed only: the bare words are ordinary
	// prose ("alert", "critical path").
	regexp.MustCompile(`(?i)\[(?:emerg|alert|crit|critical)\]`),
	// Go panic.
	regexp.MustCompile(`^panic:\s`),
	// Python traceback / exception.
	regexp.MustCompile(`(?i)Traceback \(most recent call last\)`),
	regexp.MustCompile(`(?i)\bException\b.*?:`),
	// Error class names (TypeError, AggregateError, ValueError,
	// NullPointerException). Case-sensitive so "multierror" and
	// "ErrorBoundary" stay out.
	regexp.MustCompile(`\b[A-Z][A-Za-z]*(?:Error|Exception)\b`),
	// Node.js unhandled.
	regexp.MustCompile(`(?i)UnhandledPromiseRejection|UnhandledRejection`),
	// Java / JVM stacktraces.
	regexp.MustCompile(`(?i)\bException in thread\b`),
	regexp.MustCompile(`(?i)\bjava\.lang\.\w+Exception\b`),
	// Ruby on Rails.
	regexp.MustCompile(`(?i)\bActionController::|\bActiveRecord::`),
	// HTTP 5xx in structured logs.
	regexp.MustCompile(`(?i)"status"\s*:\s*5\d\d\b`),
}

// Scanner scans LogLine for error rows and writes ErrorEvent.
type Scanner struct {
	DB       *db.DB
	Logger   *slog.Logger
	Interval time.Duration
	// BatchSize is the rows pulled per batch when the scanner is close to
	// caught up. Larger batches close a backlog faster but burn more
	// memory; 500 is a comfortable middle ground for a 4 GB box.
	BatchSize int
	// MaxBatchSize lets a batch grow with the backlog: each batch takes
	// ceil(lag / MaxBatchesPerTick) rows, clamped to [BatchSize,
	// MaxBatchSize], so one tick can drain a lag up to MaxLag. Unset (or
	// <= BatchSize) keeps batches fixed at BatchSize.
	MaxBatchSize int
	// MaxBatchesPerTick and TickBudget bound one tick's catch-up loop,
	// which runs on the leader: it stops at whichever comes first, or
	// at a short batch (caught up).
	MaxBatchesPerTick int
	TickBudget        time.Duration
	// MaxLag is how many LogLine rows the watermark may trail max(id).
	// Further behind, the scanner jumps to max(id)-MaxLag: those lines
	// are near the prune edge and nobody reads week-old error groups.
	MaxLag int64
	// OnSkip, when set, is told each time the watermark jumps ahead and
	// skippedRows lines (error lines among them) go unscanned. main.go
	// turns it into a notification; the skip is also counted in
	// kuso_errorscan_skipped_rows_total.
	OnSkip func(ctx context.Context, skippedRows int64)
	// Pods is logship's record of which pods are builds/release hooks.
	// Optional: nil, or a pod it hasn't seen, falls back to a heuristic.
	Pods *PodKinds

	// now is a test seam; nil means time.Now.
	now func() time.Time
	// g carries open error chains across batches and ticks (see hold.go).
	g *grouper
	// fedTo is the last LogLine id fed to g by this process.
	fedTo int64
	// pending holds the errors recorded since the last saveProgress, one
	// per minute row; kept is the rows each env already has in a minute.
	pending map[eventKey]*db.ErrorEvent
	kept    map[minuteKey]map[eventKey]struct{}
	// replayTo is the scannedTo of a previous process: chains starting at
	// or below it may have been recorded already and are deduplicated.
	replayTo int64
	matched  int
}

const (
	watermarkKey = "errorscan.lastLogLineId"
	// scannedToKey is the newest LogLine id fed to the grouper. The
	// watermark trails it while a chain is held open.
	scannedToKey = "errorscan.scannedTo"
)

// HeartbeatInterval is the scanner's default tick cadence, exported so
// main.go can register errorscan in the serverstate liveness registry at
// the interval it beats. main.go sets Scanner.Interval to this same value,
// and Run falls back to it when Interval is unset.
const HeartbeatInterval = 30 * time.Second

// Run is the goroutine entrypoint. Returns when ctx is canceled.
func (s *Scanner) Run(ctx context.Context) {
	if s.Interval <= 0 {
		s.Interval = HeartbeatInterval
	}
	s.applyDefaults()
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	// Run a tick immediately so a fresh boot doesn't wait Interval
	// before processing the first batch.
	s.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.tick(ctx)
			// Liveness heartbeat: the loop completed an iteration (even one
			// that hit a DB error and logged — the goroutine is alive). A
			// no-op unless registered (leader-gated in startSingletons).
			serverstate.LoopHeartbeat(serverstate.LoopErrorScan)
		}
	}
}

func (s *Scanner) applyDefaults() {
	if s.BatchSize <= 0 {
		s.BatchSize = 500
	}
	if s.MaxBatchesPerTick <= 0 {
		s.MaxBatchesPerTick = 40
	}
	if s.TickBudget <= 0 {
		s.TickBudget = 20 * time.Second
	}
	if s.MaxLag <= 0 {
		s.MaxLag = 100_000
	}
	if s.Logger == nil {
		s.Logger = slog.Default()
	}
}

// tick: read watermark → skip ahead if hopelessly behind → scan batches
// until caught up or the per-tick bound is hit. Best-effort throughout:
// a DB error logs and stops *this* tick; the next tick retries from the
// last saved watermark.
func (s *Scanner) tick(ctx context.Context) {
	if s.DB == nil {
		return
	}
	s.applyDefaults()
	wm, err := s.DB.ScannerWatermark(ctx, watermarkKey)
	if err != nil {
		s.Logger.Warn("errorscan: read watermark", "err", err)
		return
	}
	if err := s.refingerprintStep(ctx); err != nil {
		s.Logger.Warn("errorscan: rewrite fingerprints", "err", err)
	}
	if err := s.initGrouper(ctx); err != nil {
		s.Logger.Warn("errorscan: read scanned-to", "err", err)
		return
	}
	prev := wm
	wm, maxID, err := s.skipAhead(ctx, wm)
	if err != nil {
		s.Logger.Warn("errorscan: skip ahead", "err", err)
		return
	}
	if wm > prev {
		// Chains held from before the jump can't be continued by the
		// lines it skipped; record them as they stand.
		s.g.flush()
	}
	from := max(wm, s.fedTo)
	deadline := time.Now().Add(s.TickBudget)
	caughtUp := false
	defer func() { metrics.SetErrorScanLag(max(maxID-from, 0)) }()
	// Sized once from the tick's starting lag, so MaxBatchesPerTick
	// batches cover all of it.
	batch := s.batchFor(maxID - from)
	for i := 0; i < s.MaxBatchesPerTick && ctx.Err() == nil; i++ {
		scanned, next, err := s.scanBatch(ctx, from, batch)
		if err != nil {
			s.Logger.Warn("errorscan: batch", "err", err)
			return
		}
		from = next
		if scanned < batch {
			caughtUp = true
			break
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if caughtUp {
		s.g.flushSettled(s.clock(), settleWindow, maxHold)
	}
	if err := s.saveProgress(ctx); err != nil {
		s.Logger.Warn("errorscan: save watermark", "err", err)
	}
}

// batchFor sizes the next batch to the remaining lag (see MaxBatchSize).
func (s *Scanner) batchFor(lag int64) int {
	if s.MaxBatchSize <= s.BatchSize || s.MaxBatchesPerTick <= 0 {
		return s.BatchSize
	}
	n := (lag + int64(s.MaxBatchesPerTick) - 1) / int64(s.MaxBatchesPerTick)
	return int(min(max(n, int64(s.BatchSize)), int64(s.MaxBatchSize)))
}

// skipAhead moves the watermark to max(id)-MaxLag when it trails further
// than that, and returns the watermark to scan from plus max(id).
func (s *Scanner) skipAhead(ctx context.Context, wm int64) (int64, int64, error) {
	var maxID int64
	if err := s.DB.QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM "LogLine"`).Scan(&maxID); err != nil {
		return wm, 0, err
	}
	if maxID-wm <= s.MaxLag {
		return wm, maxID, nil
	}
	// Ids aren't rows: a failed insert uses up its ids. Reading past a gap
	// costs nothing, so only stored lines count as backlog.
	var backlog int64
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM "LogLine" WHERE id > $1 LIMIT $2) b`, wm, s.MaxLag+1).Scan(&backlog); err != nil {
		return wm, maxID, err
	}
	if backlog <= s.MaxLag {
		return wm, maxID, nil
	}
	target := maxID - s.MaxLag
	var skipped int64
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM "LogLine" WHERE id > $1 AND id <= $2`, wm, target).Scan(&skipped); err != nil {
		return wm, maxID, err
	}
	if err := s.DB.SaveScannerWatermark(ctx, watermarkKey, target); err != nil {
		return wm, maxID, err
	}
	s.Logger.Warn("errorscan: backlog too large, skipping ahead",
		"from", wm, "to", target, "skippedRows", skipped)
	metrics.AddErrorScanSkipped(skipped)
	if s.OnSkip != nil {
		s.OnSkip(ctx, skipped)
	}
	return target, maxID, nil
}

// candidateLineRe is a case-insensitive superset of errorPatterns,
// evaluated by Postgres (~*) so lines that can't be errors aren't sent
// to the scanner. TestCandidateRegexIsSupersetOfPatterns keeps the two
// in step: extend this whenever a pattern is added.
const candidateLineRe = `error|fatal|severe|panic|emerg|alert|crit|traceback|exception|unhandled|actioncontroller::|activerecord::|"status"\s*:\s*5`

// contGapSQL mirrors contGap for the batch query.
const contGapSQL = "100 milliseconds"

// scanBatch feeds up to BatchSize LogLine rows after `from` to the
// grouper and returns rows scanned and the last id read. Chains stay open
// across batches: a batch boundary falls anywhere, including inside a
// traceback, so only flushSettled closes a chain nothing has extended.
//
// Postgres returns the line text only for rows that can matter: those
// matching candidateLineRe, and those within contGap of the previous row
// of the same pod in the batch (or the pod's first row in the batch), which
// are the only rows the grouper could append to an open chain. Every other
// row comes back with a NULL line and is skipped, so on a quiet log stream
// the scanner pulls ids instead of text and runs no Go regex at all.
func (s *Scanner) scanBatch(ctx context.Context, from int64, batch int) (int, int64, error) {
	// $N placeholders, NOT `?`. The driver is lib/pq (see internal/db),
	// which passes `?` through as a literal — the query then fails to
	// parse on EVERY tick, so this scanner silently never populated
	// ErrorEvent. Same class of bug as the one documented in
	// handlers/log_search.go; the db package's `?`→$N shim was removed
	// in v0.18 and this query was missed. Guarded by TestTickQueryUsesPositionalPlaceholders.
	rows, err := s.DB.QueryContext(ctx, `
		WITH b AS (
			SELECT id, ts, pod, project, service, env, line
			FROM "LogLine"
			WHERE id > $1
			ORDER BY id ASC
			LIMIT $2
		), w AS (
			SELECT b.*, lag(ts) OVER (PARTITION BY pod ORDER BY id) AS prev_ts FROM b
		)
		SELECT id, ts, pod, project, service, env,
			CASE WHEN prev_ts IS NULL
			       OR ts - prev_ts <= $4::interval
			       OR line ~* $3
			     THEN line END
		FROM w
		ORDER BY id ASC`,
		from, batch, candidateLineRe, contGapSQL,
	)
	if err != nil {
		return 0, from, err
	}
	defer rows.Close()

	s.matched = 0
	scanned := 0
	maxID := from
	for rows.Next() {
		var l scanLine
		var line sql.NullString
		if err := rows.Scan(&l.id, &l.ts, &l.pod, &l.project, &l.service, &l.env, &line); err != nil {
			s.Logger.Warn("errorscan: scan row", "err", err)
			continue
		}
		scanned++
		if l.id > maxID {
			maxID = l.id
		}
		// Not a candidate and more than contGap after the pod's previous
		// line, so it can't extend a chain; feeding it would close the
		// pod's open chain, so do exactly that. A pod logship knows is
		// non-runtime is skipped, as runtimeLine would.
		if !line.Valid {
			if rt, known := s.Pods.Lookup(l.pod); !known || rt {
				s.g.close(l.pod)
			}
			continue
		}
		l.line = line.String
		if !s.runtimeLine(l.pod, l.line) {
			continue
		}
		s.g.feed(l, matchesAnyPattern(l.line))
	}
	if err := rows.Err(); err != nil {
		return scanned, from, err
	}
	s.fedTo = maxID
	if err := s.saveProgress(ctx); err != nil {
		return scanned, maxID, err
	}
	if scanned > 0 {
		s.Logger.Debug("errorscan: batch", "scanned", scanned, "matched", s.matched, "scannedTo", maxID)
	}
	return scanned, maxID, nil
}

// maxRowsPerMinute caps the distinct (pod, fingerprint) rows one env adds
// per minute. An app whose messages defeat the fingerprint (a random token
// per line) would otherwise store every line. What is past it is counted
// in one row.
const (
	maxRowsPerMinute    = 30
	overflowFingerprint = "overflow"
	overflowMessage     = "Other errors: this environment logged more than 30 different errors in a minute"
)

type eventKey struct {
	project, service, env, pod, fingerprint string
	minute                                  int64
}

type minuteKey struct {
	project, service, env string
	minute                int64
}

// add folds e into the pending rows.
func (s *Scanner) add(e db.ErrorEvent) {
	if s.pending == nil {
		s.pending = map[eventKey]*db.ErrorEvent{}
		s.kept = map[minuteKey]map[eventKey]struct{}{}
	}
	minute := e.Ts.Unix() / 60
	k := eventKey{e.Project, e.Service, e.Env, e.Pod, e.Fingerprint, minute}
	mk := minuteKey{e.Project, e.Service, e.Env, minute}
	if s.kept[mk] == nil {
		s.kept[mk] = map[eventKey]struct{}{}
	}
	if _, ok := s.kept[mk][k]; !ok {
		if len(s.kept[mk]) >= maxRowsPerMinute {
			e.Pod, e.Fingerprint, e.Message = "", overflowFingerprint, overflowMessage
			k.pod, k.fingerprint = "", overflowFingerprint
		} else {
			s.kept[mk][k] = struct{}{}
		}
	}
	if p := s.pending[k]; p != nil {
		p.Count++
		p.RawLine = e.RawLine
		p.LastLogID = max(p.LastLogID, e.LastLogID)
		if e.Ts.After(p.Ts) {
			p.Ts = e.Ts
		}
		return
	}
	e.Count = 1
	s.pending[k] = &e
}

// record folds one finished error chain into its minute's ErrorEvent.
func (s *Scanner) record(ctx context.Context, c *errorChain) {
	title := canonicalTitle(c.title, c.lines)
	e := db.ErrorEvent{
		Project:     c.head.project,
		Service:     c.head.service,
		Env:         c.head.env,
		Pod:         c.head.pod,
		Fingerprint: fingerprintFor(title),
		Message:     truncateForMessage(title),
		RawLine:     truncateForRaw(c.raw()),
		Ts:          c.head.ts,
		LastLogID:   c.head.id,
	}
	if c.head.id <= s.replayTo {
		// A previous process may have recorded this chain before it
		// stopped; the watermark only promised the held ones were not.
		dup, err := s.DB.ErrorEventRecorded(ctx, e, c.head.id)
		if err != nil {
			s.Logger.Warn("errorscan: dedupe", "err", err)
			return
		}
		if dup {
			return
		}
	}
	s.add(e)
	s.matched++
}

// matchesAnyPattern returns true if any of the error regexes hits.
// Cheap iteration — these patterns are deliberately small.
func matchesAnyPattern(line string) bool {
	quiet := quietLevelRe.MatchString(line)
	for i, p := range errorPatterns {
		if i == 0 && quiet {
			continue
		}
		if p.MatchString(line) {
			return true
		}
	}
	return false
}

// quietLevelRe matches a structured log line that declares itself
// info/debug/trace. On those, a bare "error" word is part of the message
// or a field value (a request path, a counter name), not the severity.
var quietLevelRe = regexp.MustCompile(`(?i)(?:\blevel=|"level"\s*:\s*")(?:info|debug|trace)\b`)

// normalize: lowercase, then replace the volatile tokens (UUIDs, hex
// ids, numbers) and quoted strings with placeholders, so variants that
// differ only in request ids, timestamps, durations, IPs or ports
// collapse to one hash.
//
// Numbers are matched without word boundaries: a lowercased ISO
// timestamp ("2026-11-08t19:40:05z"), a duration ("250ms", "5m0s") or a
// pointer ("0xc0001a2") glues digits to letters, and a \b-anchored match
// left those in, giving every occurrence its own group. Hex ids and
// numbers share one placeholder so an id that happens to be all digits
// (or crosses the 8-char hex threshold) still lands in the same group.
var (
	hexRe   = regexp.MustCompile(`\b(?:0x[0-9a-f]+|[0-9a-f]{8,})\b`)
	uuidRe  = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	numRe   = regexp.MustCompile(`\d+`)
	quoteRe = regexp.MustCompile(`"[^"]*"|'[^']*'`)
)

// fingerprintFor returns a 16-char hex hash of the normalized line.
// Caps the normalized form at 256 chars — a 5KB stack
// trace would otherwise produce a different fingerprint for every
// occurrence.
func fingerprintFor(line string) string {
	// Normalize first, cut after: cutting the raw line made the cut point
	// depend on how many digits the ids and IPs had ("*109" vs "*1320"),
	// which could split a quoted string and give the same error two groups.
	if len(line) > 2048 {
		line = line[:2048]
	}
	n := strings.ToLower(line)
	n = uuidRe.ReplaceAllString(n, "<id>")
	n = hexRe.ReplaceAllString(n, "<n>")
	n = numRe.ReplaceAllString(n, "<n>")
	n = quoteRe.ReplaceAllString(n, "<str>")
	if len(n) > 256 {
		n = n[:256]
	}
	sum := sha256.Sum256([]byte(n))
	return hex.EncodeToString(sum[:8])
}

// truncateForMessage caps the stored "human-readable summary" at
// ~250 chars. The full line lives in rawLine.
func truncateForMessage(line string) string {
	line = strings.TrimSpace(line)
	const max = 250
	if len(line) > max {
		return cutAtRune(line, max) + "…"
	}
	return line
}

// cutAtRune returns s cut to at most max bytes without splitting a
// multi-byte rune: Postgres rejects invalid UTF-8 in TEXT.
func cutAtRune(s string, max int) string {
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// truncateForRaw is generous for the sample line shown in the UI
// drill-down; cap at 4KB so a malicious log payload can't blow up
// a row.
func truncateForRaw(line string) string {
	const max = 4096
	if len(line) > max {
		return cutAtRune(line, max) + "…"
	}
	return line
}
