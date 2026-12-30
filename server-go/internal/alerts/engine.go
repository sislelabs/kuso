// Package alerts evaluates rules from the AlertRule table on a
// 1-minute ticker and fires notify events when a rule's threshold
// is breached. Rules throttle re-firing per their throttleSeconds
// so a constantly-failing service doesn't spam Discord.
package alerts

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/serverstate"
)

const tickInterval = 1 * time.Minute

// HeartbeatInterval is tickInterval, exported so main.go can register the
// engine in the serverstate liveness registry at the cadence it actually
// beats. Kept in lockstep with tickInterval.
const HeartbeatInterval = tickInterval

// ruleEvalTimeout bounds one rule's evaluation (perf W8). A log-match
// rule against a bloated LogLine table (or a wedged Postgres) must not
// eat the whole tick — 15s is generous for any healthy query and short
// enough that a pathological rule can't push the tick past its
// interval on its own.
const ruleEvalTimeout = 15 * time.Second

// evalWorkers bounds concurrent rule evaluations per tick. Rules are
// independent (throttle state is keyed by rule ID), so evaluating a
// handful in parallel keeps one slow rule from starving the rest while
// still capping DB/apiserver fan-out.
const evalWorkers = 4

type Engine struct {
	// DB holds alert rules + node metrics — main kuso.db.
	DB *db.DB
	// LogDB holds the LogLine table — a typed view over the same
	// Postgres database (db.AsLogDB; the separate sqlite log file
	// died in the v0.9 Postgres migration). Optional; when nil,
	// log-match alert rules are skipped with a warn log instead of
	// a hard failure (lets dev runs without log-shipping wired
	// through).
	LogDB  *db.LogDB
	Kube   *kube.Client
	Notify *notify.Dispatcher
	Logger *slog.Logger

	// PromURL is the prometheus base URL the http_* rules query
	// (KUSO_PROMETHEUS_URL overrides the in-cluster default).
	PromURL string
	// Resolver answers dns_mismatch lookups; net.DefaultResolver in prod.
	Resolver hostcheck.Resolver
	// IngressIPs (KUSO_INGRESS_IPS, comma-separated) replaces ingress-IP
	// discovery for dns_mismatch when the cluster can't see its own
	// public address (external LB, NAT).
	IngressIPs string
	httpc      *http.Client

	// lastFired is the in-memory throttle fallback keyed by rule ID.
	// The DB row (LastFiredAt via MarkAlertFired) is the durable
	// record, but if that write fails during a DB blip the rule would
	// otherwise re-fire every tick — the exact moment the operator is
	// already drowning in pages. Bounded by lastFiredMaxEntries.
	// mu makes the map safe for the concurrent rule workers below —
	// every access goes through lastFiredMem/recordFiredMem/dropFiredMem.
	mu        sync.Mutex
	lastFired map[string]time.Time
	// evaluated: the rules were evaluated at least once by this process.
	// Only touched from Run's goroutine.
	evaluated bool

	// evalTimeout / workers override ruleEvalTimeout / evalWorkers in
	// tests. Zero values mean the defaults.
	evalTimeout time.Duration
	workers     int

	// evaluateFn is a test seam for the per-rule evaluation; nil means
	// e.evaluate. Lets concurrency/timeout tests inject slow or
	// blocking evaluations without a DB.
	evaluateFn func(ctx context.Context, r *db.AlertRule, now time.Time) (bool, string, error)
	// episodicFn is the same seam for episodic kinds; nil means
	// e.evaluateEpisodic.
	episodicFn func(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error)
	// emitFn replaces e.Notify.Emit in tests; nil means e.Notify.Emit.
	emitFn func(notify.Event)
	// emitDurableFn replaces e.Notify.EmitDurable for platform events.
	emitDurableFn func(notify.Event) error

	// platform is the built-in Prometheus / traffic check state
	// (platform.go). Only touched from Run's goroutine.
	platform platformState
	// ruleFails counts consecutive failed evaluations per rule ID. Written
	// by the rule workers, guarded by mu.
	ruleFails map[string]ruleFailure
	// openEventsFn is a test seam for the open platform event rows; nil
	// reads e.DB.
	openEventsFn func(ctx context.Context) ([]db.NotificationEvent, error)
	// promScalarFn is a test seam for promScalar; nil queries Prometheus.
	promScalarFn func(ctx context.Context, q string) (float64, error)
	// promVectorFn is the same seam for the per-service rates.
	promVectorFn func(ctx context.Context, q string) (map[string]float64, error)
}

func (e *Engine) emit(ev notify.Event) {
	if e.emitFn != nil {
		e.emitFn(ev)
		return
	}
	e.Notify.Emit(ev)
}

// nodeSampleMaxAge is three sampler intervals: older figures don't say
// anything about the node now.
const nodeSampleMaxAge = 15 * time.Minute

// lastFiredMaxEntries bounds the in-memory throttle map. Rule counts
// are tiny in practice; the cap only guards against a pathological
// churn of rule IDs growing the map without bound.
const lastFiredMaxEntries = 1024

func New(d *db.DB, ld *db.LogDB, k *kube.Client, n *notify.Dispatcher, logger *slog.Logger) *Engine {
	if logger == nil {
		logger = slog.Default()
	}
	promURL := defaultPromURL
	if v := os.Getenv("KUSO_PROMETHEUS_URL"); v != "" {
		promURL = v
	}
	return &Engine{
		DB: d, LogDB: ld, Kube: k, Notify: n, Logger: logger,
		PromURL:    promURL,
		Resolver:   net.DefaultResolver,
		IngressIPs: os.Getenv("KUSO_INGRESS_IPS"),
		httpc:      &http.Client{Timeout: 5 * time.Second},
	}
}

func (e *Engine) Run(ctx context.Context) {
	if e == nil || e.DB == nil {
		return
	}
	e.Logger.Info("alert engine starting", "tick", tickInterval)
	t := time.NewTicker(tickInterval)
	defer t.Stop()
	// Run once up-front so a freshly-restarted server evaluates
	// rules without waiting a full minute.
	e.seedPlatformState(ctx)
	e.tick(ctx)
	e.platformTick(ctx, time.Now().UTC())
	for {
		select {
		case <-ctx.Done():
			e.Logger.Info("alert engine stopping")
			return
		case <-t.C:
			e.seedPlatformState(ctx)
			e.tick(ctx)
			e.platformTick(ctx, time.Now().UTC())
			serverstate.LoopHeartbeat(serverstate.LoopAlerts)
		}
	}
}

func (e *Engine) tick(ctx context.Context) {
	listCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	rules, err := e.DB.ListAlertRules(listCtx)
	if err != nil {
		e.Logger.Warn("alert list", "err", err)
		return
	}
	now := time.Now().UTC()
	e.closeStaleRows(ctx, rules, now)
	runnable := make([]db.AlertRule, 0, len(rules))
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		// Throttle: skip if we recently fired. The in-memory stamp
		// covers the window where MarkAlertFired failed and the DB
		// row still carries the stale (or nil) LastFiredAt.
		last := r.LastFiredAt
		if mem, ok := e.lastFiredMem(r.ID); ok && (last == nil || mem.After(*last)) {
			last = &mem
		}
		// Episodic rules must evaluate every tick — a throttle skip would
		// hide the clear edge. They apply the throttle as a flap cooldown
		// inside decideEpisode instead.
		if !db.IsEpisodicAlertKind(r.Kind) && last != nil && now.Sub(*last) < time.Duration(r.ThrottleSeconds)*time.Second {
			continue
		}
		runnable = append(runnable, r)
	}
	e.evalRules(ctx, runnable, now)
	e.evaluated = true
	e.ruleHealthTick(rules, now)
}

// evalRules evaluates the runnable rules with bounded concurrency and
// a per-rule timeout (perf W8). Rules used to evaluate sequentially
// inside the 1-minute tick, so ONE pathological log-match rule (regex
// against a hot LogLine table) could push the tick past its interval
// and delay every other rule. Rules are mutually independent — the
// only shared state is the lastFired fallback map (mutex-guarded), the
// DB pool, and the notify dispatcher (both concurrency-safe) — so a
// small worker pool is safe. Blocks until every rule finishes, so
// ticks still never overlap.
func (e *Engine) evalRules(ctx context.Context, rules []db.AlertRule, now time.Time) {
	workers := e.workers
	if workers <= 0 {
		workers = evalWorkers
	}
	timeout := e.evalTimeout
	if timeout <= 0 {
		timeout = ruleEvalTimeout
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for i := range rules {
		r := rules[i]
		wg.Add(1)
		sem <- struct{}{}
		safego.Go(e.Logger, "alert-rule-eval", func() {
			defer wg.Done()
			defer func() { <-sem }()
			ruleCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			e.evalOne(ruleCtx, &r, now)
		})
	}
	wg.Wait()
}

// evalOne evaluates a single rule and handles the fire path: emit the
// notify event, stamp LastFiredAt, fall back to the in-memory throttle
// stamp when the DB write fails. ctx is already bounded by the
// per-rule timeout; a rule that blows its budget surfaces as an
// evaluate error (context deadline) and is logged like any other
// broken rule.
func (e *Engine) evalOne(ctx context.Context, r *db.AlertRule, now time.Time) {
	if db.IsEpisodicAlertKind(r.Kind) {
		e.evalEpisode(ctx, r, now)
		return
	}
	// evalFn is the rule-evaluation func (test seam or the real
	// e.evaluate) — plain Go dispatch, nothing dynamic.
	evalFn := e.evaluateFn
	if evalFn == nil {
		evalFn = e.evaluate
	}
	fired, body, err := evalFn(ctx, r, now)
	e.noteRuleResult(r, err)
	if err != nil {
		e.Logger.Warn("alert evaluate", "rule", r.Name, "err", err)
		return
	}
	if !fired {
		return
	}
	if !e.emitDurable(alertEvent(r, body)) {
		return // nothing was sent, so nothing to throttle: the next tick tries again
	}
	stampCtx, sc := context.WithTimeout(ctx, 5*time.Second)
	err = e.DB.MarkAlertFired(stampCtx, r.ID, now)
	sc()
	if err != nil {
		// A swallowed MarkAlertFired error meant a DB blip re-fired
		// the alert every minute. Hold the stamp in memory until a
		// later write lands; the DB stays authoritative once it
		// does (operators backdate/clear LastFiredAt to force a
		// re-fire, and the fallback must not shadow that).
		e.Logger.Warn("alert mark fired — throttling on in-memory fallback until the stamp lands",
			"rule", r.Name, "err", err)
		e.recordFiredMem(r.ID, now)
	} else {
		e.dropFiredMem(r.ID)
	}
}

// lastFiredMem returns the in-memory last-fired stamp for a rule.
func (e *Engine) lastFiredMem(ruleID string) (time.Time, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	t, ok := e.lastFired[ruleID]
	return t, ok
}

// dropFiredMem removes the fallback stamp once the durable DB stamp
// has landed — from then on LastFiredAt rules alone.
func (e *Engine) dropFiredMem(ruleID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.lastFired, ruleID)
}

// recordFiredMem stamps the in-memory fallback. When the map would
// exceed its bound, entries older than 24h go first (any realistic
// throttle window has long expired); if that isn't enough, the oldest
// entry is evicted so the map stays bounded no matter what.
func (e *Engine) recordFiredMem(ruleID string, t time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.lastFired == nil {
		e.lastFired = make(map[string]time.Time)
	}
	if _, exists := e.lastFired[ruleID]; !exists && len(e.lastFired) >= lastFiredMaxEntries {
		cutoff := t.Add(-24 * time.Hour)
		var oldestKey string
		var oldest time.Time
		for k, v := range e.lastFired {
			if v.Before(cutoff) {
				delete(e.lastFired, k)
				continue
			}
			if oldestKey == "" || v.Before(oldest) {
				oldestKey, oldest = k, v
			}
		}
		if len(e.lastFired) >= lastFiredMaxEntries && oldestKey != "" {
			delete(e.lastFired, oldestKey)
		}
	}
	e.lastFired[ruleID] = t
}

// evaluate dispatches on rule kind. Returns (fired, body, err).
func (e *Engine) evaluate(ctx context.Context, r *db.AlertRule, now time.Time) (bool, string, error) {
	window := time.Duration(r.WindowSeconds) * time.Second
	if window <= 0 {
		window = 5 * time.Minute
	}
	since := now.Add(-window)
	switch r.Kind {
	case db.AlertKindLogMatch:
		threshold := int64(1)
		if r.ThresholdInt != nil {
			threshold = *r.ThresholdInt
		}
		if e.LogDB == nil {
			// Log search storage isn't wired (dev run, or operator
			// disabled the shipper). Skip rather than crash the
			// engine on every tick.
			e.Logger.Warn("alerts: log-match rule skipped, LogDB not wired", "rule", r.ID)
			return false, "", nil
		}
		ctxQ, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		r, err := e.withShortService(ctx, r)
		if err != nil {
			return false, "", err
		}
		// LogLine.service is the service CR's name, "<project>-<service>".
		svc := r.Service
		if svc != "" {
			svc = r.Project + "-" + svc
		}
		env := logRuleEnv(r)
		n, err := e.LogDB.CountLogMatches(ctxQ, r.Project, svc, env, r.Query, since)
		if err != nil {
			return false, "", err
		}
		if int64(n) < threshold {
			return false, "", nil
		}
		count := fmt.Sprint(n)
		if db.LogCountCapped(n) {
			count += "+"
		}
		body := fmt.Sprintf("`%s` matched %s times in %s on %s (%s)",
			summary(r.Query, 80), count, window, strings.TrimSuffix(r.Project+"/"+r.Service, "/"), env)
		return true, body, nil
	case db.AlertKindNodeCPU, db.AlertKindNodeMem, db.AlertKindNodeDisk:
		threshold := 80.0
		if r.ThresholdFloat != nil {
			threshold = *r.ThresholdFloat
		}
		return e.evaluateNode(ctx, r.Kind, threshold)
	}
	return false, "", fmt.Errorf("unknown alert kind: %s", r.Kind)
}

const productionEnv = "production"

// logRuleEnv is the environment a log_match rule counts lines of. Without
// one it is production: a preview or staging that logs the phrase is not
// what the rule's owner asked to be paged for.
func logRuleEnv(r *db.AlertRule) string {
	if r.Env != "" {
		return r.Env
	}
	return productionEnv
}

func (e *Engine) evaluateNode(ctx context.Context, kind string, threshold float64) (bool, string, error) {
	if e.Kube == nil || e.Kube.Clientset == nil {
		return false, "", nil
	}
	listCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Use the latest sample per node from NodeMetric. The sampler
	// runs every 5 min so this is fresh enough for slow-burn
	// alerting (CPU pinned, disk filling).
	// Prefer the informer cache: this runs on every alert tick and only
	// needs node NAMES, so a live cluster-wide LIST per tick is pure
	// apiserver load. Falls back to the live API when the cache is
	// unsynced (fresh boot) or absent (tests).
	var nodeNames []string
	if e.Kube.Cache != nil {
		if cached, ok := e.Kube.Cache.ListNodes(); ok {
			for _, n := range cached {
				nodeNames = append(nodeNames, n.Name)
			}
		}
	}
	if nodeNames == nil {
		nodes, err := e.Kube.Clientset.CoreV1().Nodes().List(listCtx, metav1.ListOptions{})
		if err != nil {
			return false, "", err
		}
		for i := range nodes.Items {
			nodeNames = append(nodeNames, nodes.Items[i].Name)
		}
	}
	var hot []string
	judged := 0
	for _, nodeName := range nodeNames {
		samples, err := e.DB.ListNodeMetrics(listCtx, nodeName, time.Now().Add(-nodeSampleMaxAge))
		if err != nil {
			return false, "", fmt.Errorf("read node samples: %w", err)
		}
		pct, ok := latestNodePct(samples, kind)
		if !ok {
			continue
		}
		judged++
		if pct >= threshold {
			hot = append(hot, fmt.Sprintf("%s=%.1f%%", nodeName, pct))
		}
	}
	if judged == 0 && len(nodeNames) > 0 {
		return false, "", fmt.Errorf("no node has a %s sample from the last %s (is metrics-server running?)",
			strings.TrimPrefix(kind, "node_"), nodeSampleMaxAge)
	}
	if len(hot) == 0 {
		return false, "", nil
	}
	resource := strings.TrimPrefix(kind, "node_")
	body := fmt.Sprintf("Node %s ≥ %.0f%% on: %s", strings.ToUpper(resource), threshold, strings.Join(hot, ", "))
	return true, body, nil
}

// latestNodePct is the newest sample's usage for kind. A sample without
// that figure (metrics-server or the kubelet didn't answer) has a zero
// capacity and is skipped.
func latestNodePct(samples []db.NodeMetric, kind string) (float64, bool) {
	for i := len(samples) - 1; i >= 0; i-- {
		m := samples[i]
		var used, capacity int64
		switch kind {
		case db.AlertKindNodeCPU:
			used, capacity = m.CPUUsedMilli, m.CPUCapacityMilli
		case db.AlertKindNodeMem:
			used, capacity = m.MemUsedBytes, m.MemCapacityBytes
		case db.AlertKindNodeDisk:
			used, capacity = m.DiskCapacityBytes-m.DiskAvailBytes, m.DiskCapacityBytes
		}
		if capacity > 0 {
			return float64(used) / float64(capacity) * 100, true
		}
	}
	return 0, false
}

// summary trims a string to maxLen bytes with a trailing ellipsis. Used
// to keep alert bodies legible when the user pastes a 200-char regex.
// Trims on a rune boundary — a mid-rune cut is invalid UTF-8, which
// Postgres rejects on the NotificationEvent insert.
func summary(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	cut := maxLen
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// alertEvent builds the alert.fired card for a rule. Extra carries the
// rule scope + identity for raw-webhook consumers; AlertFired reads
// project/service from it for the title, deep link and mute key.
func alertEvent(r *db.AlertRule, body string) notify.Event {
	extra := map[string]string{"rule_id": r.ID, "kind": r.Kind}
	if r.Project != "" {
		extra["project"] = r.Project
	}
	if r.Service != "" {
		extra["service"] = r.Service
	}
	return notify.AlertFired(r.Name, body, r.Severity, extra)
}
