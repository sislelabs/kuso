package alerts

import (
	"context"
	"fmt"
	"sort"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

// Built-in platform checks that run every tick regardless of the user's
// rules: a Prometheus reachability check (rule errors were only ever
// logged, so a dead Prometheus silently disabled every HTTP rule), a
// cluster-wide "traffic stopped" check (the per-env HTTP rules skip
// envs below minReq, so a dead Traefik read as healthy silence) and an
// "every host answers 5xx" check (per-service 5xx rules are opt-in).
//
// Firing state lives in memory, seeded from the still-open rows in the
// NotificationEvent table when a process starts leading: otherwise a
// restart drops the "down" flag and nothing ever sends the recovery that
// closes the row. The traffic history the "traffic stopped" check judges
// comes from Prometheus, so a fresh process needs no warm-up. The 5xx
// check's streak starts at zero, so it can't fire on a fresh process's
// first tick.

const (
	// promFailThreshold: consecutive failed ticks before
	// alert.engine_degraded. Five minutes rides out a Prometheus roll.
	promFailThreshold = 5
	// trafficQuery is total request rate across every Traefik service.
	// It doubles as the Prometheus health check and the recovery signal.
	trafficQuery = `sum(rate(traefik_service_requests_total[2m]))`
	// probeFloor (req/s) is traffic kuso generates itself: the uptime
	// watcher sends up to 3 requests a minute through Traefik's
	// ClusterIP. Those keep flowing when the public path (LB, firewall,
	// DNS) is broken, so a rate at or under this floor counts as zero.
	probeFloor = 0.075
	// trafficRecoverRate is what counts as traffic flowing again, above
	// the probe floor.
	trafficRecoverRate = 0.01

	// "Traffic stopped" means the last 15 minutes were silent right after
	// 30 minutes in which nearly every minute had real requests. Silence
	// alone can't tell dead from idle: small clusters get traffic in
	// bursts with gaps of 20+ minutes (a 48h replay of the live cluster
	// fired the old "last reading >= 0.2/s, then 3 silent minutes" rule
	// 51 times with Traefik healthy, and this rule 0 times). A cluster
	// whose traffic isn't steady never arms the check.
	//
	// quietQuery is the request rate over the quiet window.
	quietQuery = `sum(rate(traefik_service_requests_total[15m]))`
	// steadyQuery counts the minutes with real traffic in the 30 minutes
	// before the quiet window.
	steadyQuery = `count_over_time((sum(rate(traefik_service_requests_total[1m])) > 0.075)[30m:1m] offset 15m)`
	// steadyMinMinutes of the ~30 sampled minutes must have had traffic.
	steadyMinMinutes = 27

	// serviceRateQuery / service5xxRateQuery are each Traefik service's
	// request rate and its 5xx rate. When every service with traffic
	// answers mostly 5xx the cause is shared (Traefik, its middleware,
	// the network to the pods), not one app.
	serviceRateQuery    = `sum by (service) (rate(traefik_service_requests_total[5m]))`
	service5xxRateQuery = `sum by (service) (rate(traefik_service_requests_total{code=~"5.."}[5m]))`
	// activeServiceRate (req/s) is what counts as a service with traffic.
	// A preview that failed its two requests of the hour is neither
	// active nor failing.
	activeServiceRate = 0.01
	// all5xxMinServices: one app throwing 5xx is that app's problem.
	all5xxMinServices = 2
	all5xxTicks       = 3

	// How long each condition had lasted when its alert went out. The
	// recovery counts the outage from there, not from the alert.
	quietFor     = 15 * time.Minute
	all5xxFor    = all5xxTicks * tickInterval
	evalFailsFor = promFailThreshold * tickInterval
)

type platformState struct {
	promFails   int
	promLastErr string
	degraded    bool
	degradedAt  time.Time

	ingressDown bool
	downAt      time.Time

	all5xxStreak int
	all5xxDown   bool
	all5xxAt     time.Time

	rulesDegraded   bool
	rulesDegradedAt time.Time

	// seeded: the flags above were loaded from the open rows.
	seeded bool
}

// seedPlatformState sets the down flags whose event row is still open.
// It only ever sets flags, so a re-run (re-election, a retry after a
// failed read) can't drop one this process raised itself. Retried every
// tick until the read succeeds.
func (e *Engine) seedPlatformState(ctx context.Context) {
	st := &e.platform
	if st.seeded {
		return
	}
	list := e.openEventsFn
	if list == nil {
		if e.DB == nil {
			return
		}
		list = func(ctx context.Context) ([]db.NotificationEvent, error) {
			return e.DB.ListOpenNotificationEvents(ctx, []string{string(notify.EventIngressDown), string(notify.EventAlertEngineDown)})
		}
	}
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	open, err := list(qctx)
	if err != nil {
		e.Logger.Warn("alerts: read open platform events, retrying next tick", "err", err)
		return
	}
	st.seeded = true
	for _, ev := range open {
		at := ev.CreatedAt
		switch {
		case ev.Type == string(notify.EventIngressDown) && ev.Extra["source"] == "traffic stopped" && !st.ingressDown:
			st.ingressDown, st.downAt = true, at.Add(-quietFor)
		case ev.Type == string(notify.EventIngressDown) && ev.Extra["source"] == "5xx on every host" && !st.all5xxDown:
			st.all5xxDown, st.all5xxAt = true, at.Add(-all5xxFor)
		case ev.Type == string(notify.EventAlertEngineDown) && ev.Extra["source"] == "rules" && !st.rulesDegraded:
			st.rulesDegraded, st.rulesDegradedAt = true, at.Add(-evalFailsFor)
		case ev.Type == string(notify.EventAlertEngineDown) && ev.Extra["source"] == "" && !st.degraded:
			st.degraded, st.degradedAt = true, at.Add(-evalFailsFor)
		default:
			continue
		}
		e.Logger.Info("alerts: resuming an open platform alert", "type", ev.Type, "source", ev.Extra["source"], "since", at)
	}
}

type ruleFailure struct {
	count int
	err   string
}

// noteRuleResult records one evaluation. HTTP rules are left out: their
// failures mean Prometheus is unreachable, which platformTick reports.
func (e *Engine) noteRuleResult(r *db.AlertRule, err error) {
	if r.Kind == db.AlertKindHTTP5xxRate || r.Kind == db.AlertKindHTTPP95Latency {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if err == nil {
		delete(e.ruleFails, r.ID)
		return
	}
	if e.ruleFails == nil {
		e.ruleFails = map[string]ruleFailure{}
	}
	e.ruleFails[r.ID] = ruleFailure{count: e.ruleFails[r.ID].count + 1, err: err.Error()}
}

// ruleHealthTick reports rules that keep failing to evaluate: such a rule
// can never fire, which looks the same as a healthy one.
func (e *Engine) ruleHealthTick(rules []db.AlertRule, now time.Time) {
	names := map[string]string{}
	for _, r := range rules {
		if r.Enabled {
			names[r.ID] = r.Name
		}
	}
	var failing []string
	var lastErr string
	// streak: some rule failed its latest evaluations, if not yet
	// promFailThreshold of them. A degraded state resumed after a restart
	// has no counts behind it, so recovering on "none over the threshold"
	// would close it on the first tick while the rule still fails.
	streak := false
	e.mu.Lock()
	for id, f := range e.ruleFails {
		name, ok := names[id]
		if !ok {
			delete(e.ruleFails, id)
			continue
		}
		streak = true
		if f.count >= promFailThreshold {
			failing = append(failing, name)
			lastErr = f.err
		}
	}
	e.mu.Unlock()
	sort.Strings(failing)
	st := &e.platform
	switch {
	case len(failing) > 0 && !st.rulesDegraded:
		if e.emitDurable(notify.AlertRulesFailing(failing, promFailThreshold, lastErr)) {
			st.rulesDegraded, st.rulesDegradedAt = true, now.Add(-evalFailsFor)
		}
	case !streak && st.rulesDegraded:
		if e.emitDurable(notify.PlatformRecovered("alert engine (rules)", now.Sub(st.rulesDegradedAt))) {
			st.rulesDegraded = false
		}
	}
}

// promScalar runs an instant query whose result is a single unlabelled
// sample. An empty result (no series) reads as 0: that is what a sum
// over vanished Traefik series returns.
func (e *Engine) promScalar(ctx context.Context, q string) (float64, error) {
	if e.promScalarFn != nil {
		return e.promScalarFn(ctx, q)
	}
	vec, err := e.promVector(ctx, q)
	if err != nil {
		return 0, err
	}
	var total float64
	for _, v := range vec {
		total += v
	}
	return total, nil
}

func (e *Engine) promServiceRates(ctx context.Context, q string) (map[string]float64, error) {
	if e.promVectorFn != nil {
		return e.promVectorFn(ctx, q)
	}
	return e.promVector(ctx, q)
}

// platformTick runs the built-in checks once. Called from Run after the
// rule tick; never concurrently with itself. Every state flip happens
// only after its event was delivered, so a failed send (control-plane
// DB down and no channel reachable) is retried on the next tick.
func (e *Engine) platformTick(ctx context.Context, now time.Time) {
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	v, err := e.promScalar(qctx, trafficQuery)
	cancel()
	if ctx.Err() != nil {
		return // shutting down, not a Prometheus failure
	}
	st := &e.platform
	if err != nil {
		st.promFails++
		st.promLastErr = err.Error()
		if st.promFails >= promFailThreshold && !st.degraded &&
			e.emitDurable(notify.AlertEngineDegraded(st.promFails, st.promLastErr)) {
			st.degraded = true
			st.degradedAt = now.Add(-evalFailsFor)
		}
		e.Logger.Warn("alerts: prometheus check failed", "consecutive", st.promFails, "err", err)
		// Traffic state is untouched: no data is not zero traffic.
		return
	}
	if st.degraded && e.emitDurable(notify.PlatformRecovered("alert engine (Prometheus)", now.Sub(st.degradedAt))) {
		st.degraded = false
	}
	st.promFails = 0

	if st.ingressDown {
		if v >= probeFloor+trafficRecoverRate &&
			e.emitDurable(notify.PlatformRecovered("ingress traffic", now.Sub(st.downAt))) {
			st.ingressDown = false
		}
	} else if v <= probeFloor {
		e.trafficStoppedTick(ctx, now)
	}
	e.all5xxTick(ctx, now)
}

// trafficStoppedTick fires ingress.down when the quiet window is empty
// and the window before it had steady traffic. A failed query is unknown,
// not zero, and is retried next tick.
func (e *Engine) trafficStoppedTick(ctx context.Context, now time.Time) {
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	quiet, err := e.promScalar(qctx, quietQuery)
	if err != nil || quiet > probeFloor {
		return
	}
	steady, err := e.promScalar(qctx, steadyQuery)
	if err != nil || steady < steadyMinMinutes {
		return
	}
	if e.emitDurable(notify.IngressDown("traffic stopped",
		fmt.Sprintf("No requests reached any host through Traefik for %d minutes, after %d of the previous 30 minutes had steady traffic (kuso's own uptime probes excluded). Traefik, its load balancer or the public DNS/firewall path may be down.",
			int(quietFor.Minutes()), min(int(steady), 30)))) {
		e.platform.ingressDown = true
		e.platform.downAt = now.Add(-quietFor)
	}
}

// all5xxTick fires ingress.down when every service with traffic has
// answered mostly 5xx for all5xxTicks ticks in a row.
func (e *Engine) all5xxTick(ctx context.Context, now time.Time) {
	qctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	total, aerr := e.promServiceRates(qctx, serviceRateQuery)
	bad, ferr := e.promServiceRates(qctx, service5xxRateQuery)
	cancel()
	if aerr != nil || ferr != nil {
		return // unknown this tick
	}
	active, failing := 0, 0
	for svc, rate := range total {
		if rate <= activeServiceRate {
			continue
		}
		active++
		if bad[svc]/rate > 0.5 {
			failing++
		}
	}
	st := &e.platform
	if active >= all5xxMinServices && failing >= active {
		st.all5xxStreak++
		if st.all5xxStreak >= all5xxTicks && !st.all5xxDown &&
			e.emitDurable(notify.IngressDown("5xx on every host",
				fmt.Sprintf("All %d services with traffic have answered mostly 5xx for %d minutes. The cause is shared: Traefik, a middleware, or the network to the pods.",
					active, st.all5xxStreak))) {
			st.all5xxDown = true
			st.all5xxAt = now.Add(-all5xxFor)
		}
		return
	}
	st.all5xxStreak = 0
	if st.all5xxDown && e.emitDurable(notify.PlatformRecovered("ingress (5xx on every host)", now.Sub(st.all5xxAt))) {
		st.all5xxDown = false
	}
}

// emitDurable sends ev and reports whether it was delivered (outbox row
// or direct fallback).
func (e *Engine) emitDurable(ev notify.Event) bool {
	if e.emitDurableFn != nil {
		return e.emitDurableFn(ev) == nil
	}
	if e.emitFn != nil {
		e.emitFn(ev)
		return true
	}
	if e.Notify == nil {
		return false
	}
	if err := e.Notify.EmitDurable(ev); err != nil {
		e.Logger.Warn("alerts: event not delivered, retrying next tick", "type", string(ev.Type), "err", err)
		return false
	}
	return true
}
