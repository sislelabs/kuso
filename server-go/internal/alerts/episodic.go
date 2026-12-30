package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Episodic rules (http_5xx_rate, http_p95_latency, cert_expiry,
// dns_mismatch) fire once when a condition starts and send a resolution
// when it clears, instead of re-firing every throttle window. A rule can
// cover many things at once (every env of a project, every cert in the
// cluster), so an evaluation yields the set of breaching targets; a new
// target joining an open episode pages for itself alone.

const defaultPromURL = "http://kuso-prometheus.kuso.svc.cluster.local:9090"

// dnsLookupTimeout bounds one host lookup; a hung resolver must not
// eat the rule's whole evaluation budget.
const dnsLookupTimeout = 3 * time.Second

// Defaults when a rule leaves a threshold unset (API/CLI apply the same).
const (
	default5xxPct      = 5.0
	defaultP95Ms       = 1000.0
	defaultMinRequests = 20
	defaultCertDays    = 14
)

// finding is one evaluation: the breaching targets (sorted, stable keys
// such as an env name or "cert:<ns>/<name>") and a human line for each.
type finding struct {
	targets []string
	details map[string]string
}

func (f *finding) add(key, detail string) {
	if f.details == nil {
		f.details = map[string]string{}
	}
	if _, dup := f.details[key]; !dup {
		f.targets = append(f.targets, key)
	}
	f.details[key] = detail
}

type episodeAction int

const (
	actNone episodeAction = iota
	actFire
	actResolve
	// actUpdate persists a changed target set without a notification of its
	// own: one that recovered while others keep the episode open, or one
	// held back by its cooldown.
	actUpdate
)

type episodeDecision struct {
	action episodeAction
	// newTargets are the targets this fire is about.
	newTargets []string
	// targets is the episode's target set to persist after a fire.
	targets []string
	// recovered are targets that left a still-open episode; each gets
	// its own all-clear so its fire row stops needing attention.
	recovered []string
	state     map[string]db.AlertTargetState
}

// decideEpisode is the episode state machine. ThrottleSeconds acts as a
// flap cooldown per target: none notifies within it of its own last
// notification, so a condition bouncing across its threshold doesn't page
// every minute, while another service's alert holds nothing back. A held
// target counts as firing and notifies once its cooldown passes.
func decideEpisode(r *db.AlertRule, f finding, now time.Time) episodeDecision {
	throttle := time.Duration(r.ThrottleSeconds) * time.Second
	d := episodeDecision{state: map[string]db.AlertTargetState{}}
	for t, st := range r.TargetState {
		if st.Held = false; now.Sub(st.Fired) < throttle {
			d.state[t] = st
		}
	}
	open := make(map[string]bool, len(r.FiringTargets))
	for _, t := range r.FiringTargets {
		open[t] = true
	}
	breaching := make(map[string]bool, len(f.targets))
	changed := false
	for _, t := range f.targets {
		breaching[t] = true
		st, seen := r.TargetState[t]
		if open[t] && !st.Held {
			if seen {
				d.state[t] = st
			}
			continue
		}
		if seen && now.Sub(st.Fired) < throttle {
			changed = changed || !open[t]
			st.Held = true
			d.state[t] = st
			continue
		}
		d.newTargets = append(d.newTargets, t)
		d.state[t] = db.AlertTargetState{Fired: now}
	}
	for _, t := range r.FiringTargets {
		if breaching[t] {
			continue
		}
		changed = true
		if !r.TargetState[t].Held {
			d.recovered = append(d.recovered, t)
		}
	}
	d.targets = append([]string{}, f.targets...)
	sort.Strings(d.targets)
	switch {
	case len(d.newTargets) > 0:
		d.action = actFire
	case len(f.targets) == 0 && r.FiringSince != nil && len(d.recovered) > 0:
		d.action = actResolve
	case changed || len(f.targets) == 0 && r.FiringSince != nil:
		d.action = actUpdate
	}
	return d
}

// evalEpisode evaluates an episodic rule and applies the decision:
// notify + persist the episode state. An evaluation error changes
// nothing — a prometheus or apiserver blip must neither fire nor
// resolve.
func (e *Engine) evalEpisode(ctx context.Context, r *db.AlertRule, now time.Time) {
	fn := e.episodicFn
	if fn == nil {
		fn = e.evaluateEpisodic
	}
	f, err := fn(ctx, r, now)
	e.noteRuleResult(r, err)
	if err != nil {
		e.Logger.Warn("alert evaluate", "rule", r.Name, "err", err)
		return
	}
	d := decideEpisode(r, f, now)
	// Persist before notifying, on a deadline of its own: the rule ctx
	// may be nearly spent by a slow evaluation. A failed write sends
	// nothing, so the next tick retries the same transition instead of
	// re-paging every minute off the stale row.
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	// notifyOrUndo puts the episode back when its event was not recorded, so the
	// next tick reaches the same decision; if that fails too, the event is
	// kept and sent later.
	notifyOrUndo := func(ev notify.Event) bool {
		if e.emitDurable(ev) {
			return true
		}
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := e.DB.SetAlertEpisode(uctx, r.ID, r.FiringSince, r.FiringTargets, r.TargetState, nil); err != nil {
			e.Logger.Warn("alert episode undo failed; keeping its event", "rule", r.Name, "err", err)
			e.emit(ev)
		}
		return false
	}
	since := now
	if r.FiringSince != nil {
		since = *r.FiringSince
	}
	switch d.action {
	case actFire:
		if err := e.DB.SetAlertEpisode(wctx, r.ID, &since, d.targets, d.state, &now); err != nil {
			e.Logger.Warn("alert episode stamp failed; not notifying, will retry next tick", "rule", r.Name, "err", err)
			return
		}
		ev := alertEvent(r, fireBody(f, d.newTargets, len(d.targets)))
		ev.Extra["targets"] = strings.Join(d.newTargets, ",")
		if notifyOrUndo(ev) && len(d.recovered) > 0 {
			e.emit(partialResolvedEvent(r, d.recovered, d.targets))
		}
	case actUpdate:
		sinceArg := &since
		if len(d.targets) == 0 {
			sinceArg = nil
		}
		if err := e.DB.SetAlertEpisode(wctx, r.ID, sinceArg, d.targets, d.state, nil); err != nil {
			e.Logger.Warn("alert episode update failed", "rule", r.Name, "err", err)
			return
		}
		if len(d.recovered) > 0 {
			notifyOrUndo(partialResolvedEvent(r, d.recovered, d.targets))
		}
	case actResolve:
		if err := e.DB.SetAlertEpisode(wctx, r.ID, nil, nil, d.state, nil); err != nil {
			e.Logger.Warn("alert episode clear failed; not notifying, will retry next tick", "rule", r.Name, "err", err)
			return
		}
		told := *r
		told.FiringTargets = d.recovered
		notifyOrUndo(resolvedEvent(&told, now))
	}
}

func fireBody(f finding, fresh []string, total int) string {
	lines := make([]string, 0, len(fresh)+1)
	for _, t := range fresh {
		line := f.details[t]
		if len(fresh) > 1 {
			// A list: the card keeps its rows instead of the first three lines.
			line = "• " + line
		}
		lines = append(lines, line)
	}
	if older := total - len(fresh); older > 0 {
		lines = append(lines, fmt.Sprintf("(%d more already firing)", older))
	}
	return strings.Join(lines, "\n")
}

func resolvedEvent(r *db.AlertRule, now time.Time) notify.Event {
	body := "Back to normal"
	if r.FiringSince != nil {
		body += " after " + shortDuration(now.Sub(*r.FiringSince))
	}
	if len(r.FiringTargets) > 0 {
		body += " — was firing for " + strings.Join(r.FiringTargets, ", ")
	}
	extra := map[string]string{"rule_id": r.ID, "kind": r.Kind, "severity": r.Severity}
	if r.Project != "" {
		extra["project"] = r.Project
	}
	if r.Service != "" {
		extra["service"] = r.Service
	}
	return notify.AlertResolved(r.Name, body, extra)
}

// partialResolvedEvent is the all-clear for targets that recovered while
// the rule keeps firing for others. Extra["targets"] lets the feed close
// exactly the fire rows those targets opened.
func partialResolvedEvent(r *db.AlertRule, recovered, still []string) notify.Event {
	ev := resolvedEvent(r, time.Now())
	ev.Body = "Back to normal for " + strings.Join(recovered, ", ")
	if len(still) > 0 {
		ev.Body += " — still firing for " + strings.Join(still, ", ")
	}
	ev.Extra["targets"] = strings.Join(recovered, ",")
	ev.Extra["partial"] = "true"
	return ev
}

func shortDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// evaluateEpisodic dispatches an episodic rule to its evaluator.
func (e *Engine) evaluateEpisodic(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	r, err := e.withShortService(ctx, r)
	if err != nil {
		return finding{}, err
	}
	if r.Kind == db.AlertKindHealthcheckFailing {
		return e.evalHealthcheck(ctx, r, now)
	}
	if e.Kube == nil || e.Kube.Dynamic == nil {
		return finding{}, nil
	}
	switch r.Kind {
	case db.AlertKindCrashloop:
		return e.evalCrashloop(ctx, r, now)
	case db.AlertKindDeployFailed:
		return e.evalDeployFailed(ctx, r, now)
	case db.AlertKindRolloutFailing:
		return e.evalRolloutFailing(ctx, r, now)
	case db.AlertKindHTTP5xxRate:
		return e.evalHTTP5xx(ctx, r)
	case db.AlertKindHTTPP95Latency:
		return e.evalHTTPP95(ctx, r)
	case db.AlertKindCertExpiry:
		return e.evalCerts(ctx, r, now)
	case db.AlertKindDNSMismatch:
		return e.evalDNS(ctx, r)
	}
	return finding{}, fmt.Errorf("unknown alert kind: %s", r.Kind)
}

// envTarget is a KusoEnvironment reduced to what the rules scope on.
type envTarget struct {
	name, namespace       string
	project, service, env string
	hosts                 []string
	internal              bool
	healthcheck           *kube.KusoHealthcheck
}

func (t envTarget) scope() string { return notify.Scope(t.project, t.service, t.env) }

func toEnvTarget(k *kube.KusoEnvironment) envTarget {
	t := envTarget{
		name: k.Name, namespace: k.Namespace,
		project:     k.Spec.Project,
		service:     k.Labels[kube.LabelService],
		env:         k.Labels[kube.LabelEnv],
		internal:    k.Spec.Internal,
		healthcheck: k.Spec.Healthcheck,
	}
	if t.project == "" {
		t.project = k.Labels[kube.LabelProject]
	}
	if t.service == "" {
		t.service = strings.TrimPrefix(k.Spec.Service, t.project+"-")
	}
	seen := map[string]struct{}{}
	for _, h := range append([]string{k.Spec.Host}, k.Spec.AdditionalHosts...) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		seen[h] = struct{}{}
		t.hosts = append(t.hosts, h)
	}
	return t
}

// withShortService returns r with Service as the service's short name.
// Rules store it short ("web") or with the project in front ("shop-web"),
// and a short name may itself start with the project ("shop-api" in shop),
// so the project's real services decide which one is meant.
func (e *Engine) withShortService(ctx context.Context, r *db.AlertRule) (*db.AlertRule, error) {
	short, prefixed := strings.CutPrefix(r.Service, r.Project+"-")
	if r.Project == "" || !prefixed || short == "" {
		return r, nil
	}
	if e.Kube != nil && e.Kube.Dynamic != nil {
		svcs, err := e.Kube.ListProjectServices(ctx, "", r.Project)
		if err != nil {
			return nil, fmt.Errorf("list services: %w", err)
		}
		for i := range svcs {
			if svcs[i].Name == r.Project+"-"+r.Service {
				return r, nil
			}
		}
	}
	scoped := *r
	scoped.Service = short
	return &scoped, nil
}

// inScope applies the rule's project/service/env scoping. r.Service is the
// short name (withShortService); env matches the env label ("production")
// or the full CR name.
func inScope(r *db.AlertRule, t envTarget) bool {
	if r.Project != "" && t.project != r.Project {
		return false
	}
	if r.Service != "" && t.service != r.Service {
		return false
	}
	if r.Env != "" && t.env != r.Env && t.name != r.Env {
		return false
	}
	return true
}

func (e *Engine) listEnvs(ctx context.Context) ([]envTarget, error) {
	envs, err := e.Kube.ListKusoEnvironments(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	out := make([]envTarget, 0, len(envs))
	for i := range envs {
		out = append(out, toEnvTarget(&envs[i]))
	}
	return out, nil
}

func (e *Engine) scopedEnvs(ctx context.Context, r *db.AlertRule) ([]envTarget, error) {
	all, err := e.listEnvs(ctx)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, t := range all {
		if inScope(r, t) {
			out = append(out, t)
		}
	}
	return out, nil
}

func ruleWindow(r *db.AlertRule) time.Duration {
	if r.WindowSeconds <= 0 {
		return 5 * time.Minute
	}
	return time.Duration(r.WindowSeconds) * time.Second
}

func thresholdFloat(r *db.AlertRule, def float64) float64 {
	if r.ThresholdFloat != nil {
		return *r.ThresholdFloat
	}
	return def
}

func thresholdInt(r *db.AlertRule, def int64) int64 {
	if r.ThresholdInt != nil {
		return *r.ThresholdInt
	}
	return def
}

// ---- http_5xx_rate / http_p95_latency --------------------------------

// traefikMatcher builds a service=~ matcher for the envs' traefik services.
func traefikMatcher(envs []envTarget) string {
	var alts []string
	for _, t := range envs {
		alts = append(alts, kube.TraefikServices(t.namespace, t.name)...)
	}
	sort.Strings(alts)
	return "(" + strings.Join(alts, "|") + ")"
}

// perEnv sums a by-service vector into per-env totals. NaN samples
// (histogram_quantile over zero traffic) are skipped.
func perEnv(envs []envTarget, vec map[string]float64, combine func(a, b float64) float64) map[string]float64 {
	out := map[string]float64{}
	for _, t := range envs {
		for _, svc := range kube.TraefikServices(t.namespace, t.name) {
			v, ok := vec[svc]
			if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
				continue
			}
			if cur, seen := out[t.name]; seen {
				v = combine(cur, v)
			}
			out[t.name] = v
		}
	}
	return out
}

func sum(a, b float64) float64 { return a + b }

// minPromRangeSeconds floors the PromQL range of the http_* rules.
// Prometheus 3 range selectors are left-open, so a window at or below
// the 15s scrape interval holds a single sample and increase()/rate()
// return nothing: a short-window rule would silently never fire.
const minPromRangeSeconds = 60

func promRangeSeconds(win time.Duration) int {
	return max(int(win.Seconds()), minPromRangeSeconds)
}

func (e *Engine) evalHTTP5xx(ctx context.Context, r *db.AlertRule) (finding, error) {
	envs, err := e.scopedEnvs(ctx, r)
	if err != nil || len(envs) == 0 {
		return finding{}, err
	}
	win := ruleWindow(r)
	m := traefikMatcher(envs)
	secs := promRangeSeconds(win)
	totalVec, err := e.promVector(ctx, fmt.Sprintf(
		`sum by (service) (increase(traefik_service_requests_total{service=~"%s"}[%ds]))`, m, secs))
	if err != nil {
		return finding{}, err
	}
	badVec, err := e.promVector(ctx, fmt.Sprintf(
		`sum by (service) (increase(traefik_service_requests_total{service=~"%s",code=~"5.."}[%ds]))`, m, secs))
	if err != nil {
		return finding{}, err
	}
	total, bad := perEnv(envs, totalVec, sum), perEnv(envs, badVec, sum)
	threshold := thresholdFloat(r, default5xxPct)
	minReq := float64(thresholdInt(r, defaultMinRequests))
	var f finding
	var quiet []envTarget
	for _, t := range envs {
		n := total[t.name]
		open := slices.Contains(r.FiringTargets, t.name)
		if n <= 0 {
			if open {
				quiet = append(quiet, t)
			}
			continue
		}
		// The minimum keeps a quiet env from opening on three requests. An
		// open one is judged on the requests it still gets.
		if n < minReq && !open {
			continue
		}
		pct := bad[t.name] / n * 100
		if pct >= threshold {
			f.add(t.name, fmt.Sprintf("%s: %.1f%% of %.0f requests returned 5xx over %s (threshold %g%%)",
				t.scope(), pct, n, shortDuration(win), threshold))
		}
	}
	if err := e.holdQuiet(ctx, quiet, &f, win); err != nil {
		return finding{}, err
	}
	sort.Strings(f.targets)
	return f, nil
}

func (e *Engine) evalHTTPP95(ctx context.Context, r *db.AlertRule) (finding, error) {
	envs, err := e.scopedEnvs(ctx, r)
	if err != nil || len(envs) == 0 {
		return finding{}, err
	}
	win := ruleWindow(r)
	m := traefikMatcher(envs)
	secs := promRangeSeconds(win)
	totalVec, err := e.promVector(ctx, fmt.Sprintf(
		`sum by (service) (increase(traefik_service_requests_total{service=~"%s"}[%ds]))`, m, secs))
	if err != nil {
		return finding{}, err
	}
	p95Vec, err := e.promVector(ctx, fmt.Sprintf(
		`histogram_quantile(0.95, sum by (service, le) (rate(traefik_service_request_duration_seconds_bucket{service=~"%s"}[%ds])))`, m, secs))
	if err != nil {
		return finding{}, err
	}
	total, p95 := perEnv(envs, totalVec, sum), perEnv(envs, p95Vec, math.Max)
	thresholdMs := thresholdFloat(r, defaultP95Ms)
	minReq := float64(thresholdInt(r, defaultMinRequests))
	var f finding
	var quiet []envTarget
	for _, t := range envs {
		sec, ok := p95[t.name]
		n := total[t.name]
		open := slices.Contains(r.FiringTargets, t.name)
		if !ok || n <= 0 {
			if open {
				quiet = append(quiet, t)
			}
			continue
		}
		if n < minReq && !open {
			continue
		}
		if ms := sec * 1000; ms >= thresholdMs {
			f.add(t.name, fmt.Sprintf("%s: p95 latency %.0fms over %s across %.0f requests (threshold %.0fms)",
				t.scope(), ms, shortDuration(win), n, thresholdMs))
		}
	}
	if err := e.holdQuiet(ctx, quiet, &f, win); err != nil {
		return finding{}, err
	}
	sort.Strings(f.targets)
	return f, nil
}

// quietHold is how long an open http alert stays open without a request:
// silence does not say the env works again, and an env nobody calls any
// more should not stay open for good.
const quietHold = time.Hour

// holdQuiet keeps the open envs that got no request in the window, until
// they have been silent for quietHold. It also keeps them while Prometheus
// has nothing from that far back: its storage is lost when its pod is
// replaced, and "no requests" then says nothing about them.
func (e *Engine) holdQuiet(ctx context.Context, quiet []envTarget, f *finding, win time.Duration) error {
	if len(quiet) == 0 {
		return nil
	}
	secs := max(promRangeSeconds(win), int(quietHold.Seconds()))
	vec, err := e.promVector(ctx, fmt.Sprintf(
		`sum by (service) (increase(traefik_service_requests_total{service=~"%s"}[%ds]))`, traefikMatcher(quiet), secs))
	if err != nil {
		return err
	}
	recent := perEnv(quiet, vec, sum)
	var silent []envTarget
	for _, t := range quiet {
		if recent[t.name] > 0 {
			f.add(t.name, fmt.Sprintf("%s: no requests in the last %s; it was failing when they stopped", t.scope(), shortDuration(win)))
			continue
		}
		silent = append(silent, t)
	}
	if len(silent) == 0 {
		return nil
	}
	n, err := e.promScalar(ctx, fmt.Sprintf(`count(up offset %ds)`, secs))
	if err != nil || n > 0 {
		return err
	}
	for _, t := range silent {
		f.add(t.name, t.scope()+": Prometheus was restarted and has no data for the whole window yet")
	}
	return nil
}

// promVector runs an instant query and returns value by "service" label.
func (e *Engine) promVector(ctx context.Context, query string) (map[string]float64, error) {
	base := e.PromURL
	if base == "" {
		base = defaultPromURL
	}
	c := e.httpc
	if c == nil {
		c = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?"+url.Values{"query": {query}}.Encode(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("prometheus: status %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			Result []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("prometheus: decode: %w", err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("prometheus: %s", body.Error)
	}
	out := make(map[string]float64, len(body.Data.Result))
	for _, s := range body.Data.Result {
		str, ok := s.Value[1].(string)
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(str, 64)
		if err != nil {
			continue
		}
		out[s.Metric["service"]] = v
	}
	return out, nil
}

// ---- cert_expiry -------------------------------------------------------

func (e *Engine) evalCerts(ctx context.Context, r *db.AlertRule, now time.Time) (finding, error) {
	certs, err := hostcheck.ListCertificates(ctx, e.Kube.Dynamic)
	if err != nil {
		// No cert-manager CRD → nothing to watch, not a broken rule.
		if apierrors.IsNotFound(err) {
			return finding{}, nil
		}
		return finding{}, err
	}
	envs, err := e.listEnvs(ctx)
	if err != nil {
		return finding{}, err
	}
	byHost := map[string]envTarget{}
	for _, t := range envs {
		for _, h := range t.hosts {
			byHost[h] = t
		}
	}
	scoped := r.Project != "" || r.Service != "" || r.Env != ""
	days := int(thresholdInt(r, defaultCertDays))
	var f finding
	for _, c := range certs {
		problem, bad := hostcheck.CertProblem(c, now, days)
		owner, owned := envTarget{}, false
		for _, n := range c.DNSNames {
			if t, ok := byHost[strings.ToLower(n)]; ok {
				owner, owned = t, true
				break
			}
		}
		if scoped && (!owned || !inScope(r, owner)) {
			continue
		}
		if !bad {
			continue
		}
		where := strings.Join(c.DNSNames, ", ")
		if owned {
			where += " (" + owner.scope() + ")"
		}
		f.add("cert:"+c.Namespace+"/"+c.Name, fmt.Sprintf("%s: certificate %s", where, problem))
	}
	sort.Strings(f.targets)
	return f, nil
}

// ---- dns_mismatch ------------------------------------------------------

func (e *Engine) evalDNS(ctx context.Context, r *db.AlertRule) (finding, error) {
	if e.Kube.Clientset == nil || e.Resolver == nil {
		return finding{}, nil
	}
	envs, err := e.scopedEnvs(ctx, r)
	if err != nil || len(envs) == 0 {
		return finding{}, err
	}
	expected, err := hostcheck.ExpectedIngressIPs(ctx, e.Kube.Clientset, e.IngressIPs)
	if err != nil {
		return finding{}, err
	}
	if len(expected) == 0 {
		return finding{}, errors.New("no ingress IPs known (no traefik LoadBalancer address or node IPs); set KUSO_INGRESS_IPS")
	}
	hostEnv := map[string]envTarget{}
	var hosts []string
	for _, t := range envs {
		if t.internal {
			continue
		}
		for _, h := range t.hosts {
			if _, dup := hostEnv[h]; dup || !hostcheck.Checkable(h) {
				continue
			}
			hostEnv[h] = t
			hosts = append(hosts, h)
		}
	}
	firing := make(map[string]struct{}, len(r.FiringTargets))
	for _, t := range r.FiringTargets {
		firing[t] = struct{}{}
	}
	var f finding
	results := hostcheck.CheckHosts(ctx, e.Resolver, hosts, expected, dnsLookupTimeout)
	transient := 0
	for _, res := range results {
		scope := hostEnv[res.Host].scope()
		key := "dns:" + res.Host
		if res.Status == hostcheck.DNSUnresolved && !dnsDefinitive(res.Err) {
			// A resolver timeout or SERVFAIL says nothing about the
			// domain: keep the host's previous state rather than firing
			// (or resolving) on a CoreDNS blip.
			transient++
			if _, was := firing[key]; was {
				f.add(key, fmt.Sprintf("%s (%s) lookup failed: %v", res.Host, scope, res.Err))
			}
			continue
		}
		switch res.Status {
		case hostcheck.DNSMismatch:
			f.add("dns:"+res.Host, fmt.Sprintf("%s (%s) resolves to %s, expected one of %s",
				res.Host, scope, strings.Join(res.Resolved, ", "), strings.Join(expected, ", ")))
		case hostcheck.DNSUnresolved:
			reason := "no records"
			if res.Err != nil {
				reason = res.Err.Error()
			}
			f.add("dns:"+res.Host, fmt.Sprintf("%s (%s) does not resolve: %s", res.Host, scope, reason))
		}
	}
	if len(results) > 0 && transient*2 > len(results) {
		return finding{}, fmt.Errorf("dns lookups failing for %d/%d hosts; resolver unhealthy", transient, len(results))
	}
	sort.Strings(f.targets)
	return f, nil
}

// dnsDefinitive reports whether a failed lookup is an answer about the
// domain (NXDOMAIN, no records) rather than a resolver failure.
func dnsDefinitive(err error) bool {
	if err == nil {
		return true
	}
	var de *net.DNSError
	return errors.As(err, &de) && de.IsNotFound
}
