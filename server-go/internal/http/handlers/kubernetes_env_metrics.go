package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// Per-env runtime telemetry: pod-level CPU/RAM snapshots from
// metrics-server, traffic + latency timeseries proxied off the
// in-cluster Prometheus. Both surfaces tolerate missing backends —
// empty list / empty series rather than 5xx — so the panel renders a
// clean "no data yet" state instead of an error banner.

// promBaseURL is the in-cluster Prometheus endpoint. Override via
// KUSO_PROMETHEUS_URL when running outside the cluster (tests, dev).
const promBaseURL = "http://kuso-prometheus.kuso.svc.cluster.local:9090"

// promHTTPClient is a small client we reuse for PromQL proxying. The
// in-cluster prometheus is on the same network — short timeout is
// fine and keeps misbehaving prom from wedging the kuso server.
var promHTTPClient = &http.Client{Timeout: 10 * time.Second, Transport: newPromTransport()}

// envMetricsResponse is the JSON wire shape: a list of per-pod
// resource snapshots plus the timestamp the metrics-server emitted.
type envMetricsResponse struct {
	Env    string         `json:"env"`
	Window string         `json:"window,omitempty"`
	Pods   []podMetricRow `json:"pods"`
	// MetricsAvailable is false when metrics-server didn't answer: then no
	// pods means "unknown", not "none running".
	MetricsAvailable bool `json:"metricsAvailable"`
}

type podMetricRow struct {
	Pod       string `json:"pod"`
	Timestamp string `json:"timestamp,omitempty"`
	CPUm      int64  `json:"cpuMillicores"`
	MemBytes  int64  `json:"memBytes"`
}

// EnvMetrics returns the current CPU + memory usage for every pod in
// the named env. Sources from metrics.k8s.io/v1beta1 PodMetrics via
// the dynamic client (avoids pulling in k8s.io/metrics as a separate
// module dep). Returns an empty list when the env has no pods yet, and with
// metricsAvailable=false when metrics-server isn't installed.
func (h *KubernetesHandler) EnvMetrics(w http.ResponseWriter, r *http.Request) {
	envName := chi.URLParam(r, "env")
	if envName == "" {
		writeErr(w, http.StatusBadRequest, "missing env")
		return
	}
	ctx, cancel := kubeCtx(r)
	defer cancel()
	// Project-scope check. Pre-fix this handler returned pod-level
	// metrics for any env name the caller could guess — a viewer
	// on project A could read project B's pod CPU/mem. Now we
	// resolve the env CR → spec.project and gate on the caller's
	// ProjectMembership before listing metrics.
	envNS, ok := h.requireEnvAccessAnyNS(ctx, w, envName, db.ProjectRoleViewer)
	if !ok {
		return
	}

	// Shares the namespace-wide cached fetch with the project cards
	// (see metrics_cache.go), then filters to this env in memory. Unlike
	// the project card this is a single deliberate view rather than a
	// fan-out, so the win here is smaller — but when a card poll has
	// just warmed the entry, opening the overlay costs nothing upstream.
	items, ok := listPodMetricsCached(ctx, h.Kube, envNS)
	if !ok {
		writeJSON(w, http.StatusOK, envMetricsResponse{Env: envName, Pods: []podMetricRow{}})
		return
	}
	mine := make([]unstructured.Unstructured, 0, len(items))
	for i := range items {
		if podMetricsInstance(items[i]) == envName {
			mine = append(mine, items[i])
		}
	}
	out := envMetricsResponse{Env: envName, MetricsAvailable: true, Pods: make([]podMetricRow, 0, len(mine))}
	for i := range mine {
		item := mine[i].Object
		row := podMetricRow{Pod: mine[i].GetName()}
		if ts, ok := item["timestamp"].(string); ok {
			row.Timestamp = ts
		}
		if win, ok := item["window"].(string); ok && out.Window == "" {
			out.Window = win
		}
		// Sum across containers in the pod. The metrics-server
		// emits one entry per container under .containers[].usage.
		if containers, ok := item["containers"].([]any); ok {
			for _, c := range containers {
				cm, ok := c.(map[string]any)
				if !ok {
					continue
				}
				usage, ok := cm["usage"].(map[string]any)
				if !ok {
					continue
				}
				if cpu, ok := usage["cpu"].(string); ok {
					row.CPUm += parseCPU(cpu)
				}
				if mem, ok := usage["memory"].(string); ok {
					row.MemBytes += parseQuantity(mem)
				}
			}
		}
		out.Pods = append(out.Pods, row)
	}
	writeJSON(w, http.StatusOK, out)
}

// projectMetricsResponse is the JSON wire shape for the project-card
// rollup: a single summed snapshot across every production env in the
// project. Counts of pods/envs help the UI explain "0 / 0" when a
// project hasn't deployed anything yet vs. "metrics-server down".
type projectMetricsResponse struct {
	Project  string `json:"project"`
	CPUm     int64  `json:"cpuMillicores"`
	MemBytes int64  `json:"memBytes"`
	Pods     int    `json:"pods"`
	Envs     int    `json:"envs"`
}

// ProjectMetrics returns CPU + memory summed across every production
// KusoEnvironment in the project. Powers the resource line on the
// /projects landing-page cards. Empty/zero results when:
//   - the project has no production envs (Pods=0, Envs=0)
//   - metrics-server is missing (graceful fall-through; Pods=0)
//   - the user lacks viewer role on the project (403)
//
// We deliberately limit to kind="production" so previews coming and
// going don't make the card numbers jitter; the per-env panel under
// /projects/<name> still shows preview env metrics individually.
func (h *KubernetesHandler) ProjectMetrics(w http.ResponseWriter, r *http.Request) {
	project := chi.URLParam(r, "project")
	if project == "" {
		writeErr(w, http.StatusBadRequest, "missing project")
		return
	}
	ctx, cancel := kubeCtx(r)
	defer cancel()
	if !requireEnvScope(ctx, w, project, envLabelTarget(h.Kube, h.Namespace, project, r.URL.Query().Get("env"))) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	// ?env=<group> scopes the rollup to one env-group (staging, preview-pr-N);
	// default production keeps the dashboard card stable.
	group := r.URL.Query().Get("env")
	if group == "" {
		group = "production"
	}
	out := projectMetricsResponse{Project: project}
	if h.Kube == nil {
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Resolve project → production env CR names. The instance label on
	// metrics-server pods matches the env CR name, so once we have the
	// list we filter pod metrics by `app.kubernetes.io/instance in
	// (env1, env2, ...)`.
	projectNS := h.projectNamespace(ctx, project)
	envs, err := h.Kube.ListKusoEnvironmentsByLabels(ctx, projectNS, map[string]string{
		"kuso.sislelabs.com/project": project,
	})
	if err != nil {
		// Treat list failure as "no data" — the card just shows "—"
		// rather than an error banner.
		writeJSON(w, http.StatusOK, out)
		return
	}
	prodEnvs := make(map[string]struct{}, len(envs))
	for i := range envs {
		// Scope to the env-GROUP via the env label. spec.kind="production"
		// is also set on staging clones, so keying on it would inflate the
		// prod card with clone metrics.
		if envs[i].Labels[kube.LabelEnv] == group {
			prodEnvs[envs[i].Name] = struct{}{}
		}
	}
	out.Envs = len(prodEnvs)
	if len(prodEnvs) == 0 {
		writeJSON(w, http.StatusOK, out)
		return
	}
	// Fetch the namespace's pod metrics ONCE (cached, 5s TTL) and filter
	// to this project's production envs in memory.
	//
	// This used to issue a label-selected LIST against metrics.k8s.io per
	// request. The dashboard renders one card per project and polls every
	// 30s, so at 100 projects that was 100 metrics-server queries per
	// cycle per viewer — and metrics-server is a single replica that
	// degrades well before the kube apiserver does. It was the first
	// thing to fall over as project count grew. Now every card on the
	// page shares one upstream fetch.
	//
	// metrics.k8s.io has no watch verb (it's an aggregated API over an
	// in-memory window), so a TTL cache is the right tool here rather
	// than an informer.
	items, ok := listPodMetricsCached(ctx, h.Kube, projectNS)
	if !ok {
		// metrics-server missing or transient API outage — return zeros
		// rather than 500ing the card. The UI renders a "—" state.
		writeJSON(w, http.StatusOK, out)
		return
	}
	for i := range items {
		if _, mine := prodEnvs[podMetricsInstance(items[i])]; !mine {
			continue
		}
		if sumPodMetricsUsage(items[i], &out.CPUm, &out.MemBytes) {
			out.Pods++
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// timeseriesResponse mirrors the PromQL `query_range` shape, simplified
// for the kuso UI: one series per metric, points are [unixSeconds, value].
type timeseriesResponse struct {
	Env    string                  `json:"env"`
	Range  string                  `json:"range"`
	Step   string                  `json:"step"`
	Series map[string][][2]float64 `json:"series"` // metric name → [t, v] points
	// Traffic says why the request series is empty, so the panel can tell
	// "no traffic" from "nothing is measuring traffic". One of
	// trafficOK, trafficIdle, trafficNever, trafficUnscraped,
	// trafficUnavailable.
	Traffic string `json:"traffic"`
	// Totals over the whole range; nil when Prometheus didn't answer.
	Totals *trafficTotals `json:"totals,omitempty"`
	// P95FloorMs: a p95 at or under it means "faster than this".
	P95FloorMs int `json:"p95FloorMs"`
}

const (
	// trafficOK: requests were recorded in the range.
	trafficOK = "ok"
	// trafficIdle: the env has request counters, just none in the range.
	trafficIdle = "idle"
	// trafficNever: Prometheus scrapes the ingress, but no request has
	// reached this env since the ingress's counters started.
	trafficNever = "never"
	// trafficUnscraped: Prometheus answers but holds no ingress request
	// metrics at all.
	trafficUnscraped = "unscraped"
	// trafficUnavailable: Prometheus didn't answer.
	trafficUnavailable = "unavailable"
)

// classifyTraffic explains an empty request series with two instant
// queries; it only runs when the series is empty.
func classifyTraffic(ctx context.Context, matcher string, requests [][2]float64, rangeErr error) string {
	if rangeErr != nil {
		return trafficUnavailable
	}
	if len(requests) > 0 {
		return trafficOK
	}
	n, err := promInstantCount(ctx, fmt.Sprintf(`count(traefik_service_requests_total{service=~"%s"})`, matcher))
	if err != nil {
		return trafficUnavailable
	}
	if n > 0 {
		return trafficIdle
	}
	n, err = promInstantCount(ctx, `count(traefik_service_requests_total)`)
	if err != nil {
		return trafficUnavailable
	}
	if n > 0 {
		return trafficNever
	}
	return trafficUnscraped
}

// promInstantCount runs an instant query whose result is one scalar-ish
// sample (a count()); an empty result is 0.
func promInstantCount(ctx context.Context, query string) (float64, error) {
	base := promBaseURL
	if v := os.Getenv("KUSO_PROMETHEUS_URL"); v != "" {
		base = v
	}
	u := base + "/api/v1/query?" + url.Values{"query": {query}}.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := promHTTPClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("prometheus: status %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			Result []struct {
				Value []any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return 0, err
	}
	if body.Status != "success" {
		return 0, fmt.Errorf("prometheus: status %q", body.Status)
	}
	if len(body.Data.Result) == 0 || len(body.Data.Result[0].Value) != 2 {
		return 0, nil
	}
	v, _ := body.Data.Result[0].Value[1].(string)
	n, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("prometheus: bad value %q", v)
	}
	return n, nil
}

// EnvTimeseries returns request rate / error rate / p95 latency for
// the env over a given range (e.g. range=1h, step=30s). Backed by
// PromQL queries against the in-cluster prometheus.
func (h *KubernetesHandler) EnvTimeseries(w http.ResponseWriter, r *http.Request) {
	envName := chi.URLParam(r, "env")
	if envName == "" {
		writeErr(w, http.StatusBadRequest, "missing env")
		return
	}
	tsCtx, tsCancel := kubeCtx(r)
	defer tsCancel()
	envNS, ok := h.requireEnvAccessAnyNS(tsCtx, w, envName, db.ProjectRoleViewer)
	if !ok {
		return
	}
	envCR, err := h.Kube.GetKusoEnvironment(tsCtx, envNS, envName)
	if err != nil {
		envCR = nil
	}
	rangeStr := r.URL.Query().Get("range")
	if rangeStr == "" {
		rangeStr = "1h"
	}
	stepStr := r.URL.Query().Get("step")
	if stepStr == "" {
		stepStr = pickStep(rangeStr)
	}
	dur, err := parseRangeDuration(rangeStr)
	if err != nil || dur > 30*24*time.Hour {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid range %q: use a Go duration (15m, 1h, 24h) or days/weeks (7d, 2w), max 30d", rangeStr))
		return
	}
	end := time.Now().UTC()
	start := end.Add(-dur)

	// Service-name selector for traefik. Actual label format is
	//   service="<namespace>-<envname>-http@kubernetes"
	// (with namespace prefix and -http suffix for the typical http
	// backend). The Ingress's underlying k8s Service is named after
	// the env CR, in the env's namespace. The trailing "-" anchors the
	// env name so preview pr-1 doesn't also count pr-10..pr-19.
	matcher := envTraefikMatcher(envNS, envName)

	// The rate window scales with the step. A fixed [1m] window at the
	// 1h step a 7d range uses would sample one minute per hour, so most
	// points land between scrapes and the panel reads as a flat zero
	// line despite Prometheus holding the data.
	win := rateWindow(stepStr)

	queries := map[string]string{
		// requests/s — sum across all status codes & methods
		"requests": fmt.Sprintf(
			`sum(rate(traefik_service_requests_total{service=~"%s"}[%s]))`, matcher, win),
		// 5xx error rate as a fraction of all requests
		"errors": errorRateQuery(matcher, win),
		// p95 latency in ms
		"p95ms": fmt.Sprintf(
			`1000 * histogram_quantile(0.95, sum by (le) (rate(traefik_service_request_duration_seconds_bucket{service=~"%s"}[%s])))`,
			matcher, win),
	}

	out := timeseriesResponse{
		Env:    envName,
		Range:  rangeStr,
		Step:   stepStr,
		Series: map[string][][2]float64{},
	}

	ctx, cancel := kubeCtx(r)
	defer cancel()

	var requestsErr error
	for name, q := range queries {
		points, perr := promQueryRange(ctx, q, start, end, stepStr)
		if name == "requests" {
			requestsErr = perr
		}
		if perr != nil {
			// Don't fail the whole response — return what we have and
			// let the panel fall back to an empty series. Common case
			// is "no data yet" which the UI renders as a flat line.
			out.Series[name] = [][2]float64{}
			continue
		}
		out.Series[name] = points
	}
	out.P95FloorMs = firstBucketMs
	if totals, terr := envTrafficTotals(ctx, matcher, dur); terr == nil {
		out.Totals = &totals
	}
	if stepDur, serr := time.ParseDuration(stepStr); serr == nil && stepDur >= time.Second {
		logged, lerr := h.loggedErrors(ctx, envCR, start, stepDur)
		if lerr != nil && h.Logger != nil {
			h.Logger.Warn("timeseries: request log", "env", envName, "err", lerr)
		}
		if winDur, werr := time.ParseDuration(win); werr == nil && len(logged) > 0 {
			out.Series["requests"], out.Series["errors"] = addUnroutedErrors(out.Series["requests"], out.Series["errors"], out.Totals, logged, stepDur, winDur)
		}
	}
	out.Traffic = classifyTraffic(ctx, matcher, out.Series["requests"], requestsErr)
	writeJSON(w, http.StatusOK, out)
}

// envTraefikMatcher is the PromQL regex for an env's Traefik service
// label, "<namespace>-<envname>-<port>@kubernetes".
func envTraefikMatcher(namespace, envName string) string {
	return escapePromLabel(regexp.QuoteMeta(namespace+"-"+envName+"-")) + ".*@kubernetes"
}

// projectNamespace is the namespace a project's env CRs and pods live
// in: spec.namespace when set, else the home namespace.
func (h *KubernetesHandler) projectNamespace(ctx context.Context, project string) string {
	if h.Kube != nil {
		if p, err := lookupCR(ctx, h.Kube, kube.GVRProjects, h.Namespace, project); err == nil {
			if ns, _, _ := unstructured.NestedString(p.Object, "spec", "namespace"); ns != "" {
				return ns
			}
		}
	}
	return h.Namespace
}

// requireEnvAccessAnyNS gates a kube envs/{env} handler by the project the
// env belongs to (env CR → spec.project → membership). The env may live in
// a project's custom namespace: it looks in the home namespace, then in
// every project namespace, and returns the namespace it found the env in.
func (h *KubernetesHandler) requireEnvAccessAnyNS(ctx context.Context, w http.ResponseWriter, envName string, role db.ProjectRole) (string, bool) {
	if h.Kube == nil || h.DB == nil {
		writeErr(w, http.StatusNotFound, "environment not found")
		return "", false
	}
	envCR, ns := h.findEnv(ctx, envName)
	project := ""
	if envCR != nil {
		project = envCR.Spec.Project
	}
	if !requireEnvScope(ctx, w, project, envTarget(func(context.Context) (*kube.KusoEnvironment, error) {
		if envCR == nil {
			return nil, kube.ErrEnvNotFound
		}
		return envCR, nil
	})) {
		return "", false
	}
	if project == "" {
		writeErr(w, http.StatusNotFound, "environment not found")
		return "", false
	}
	if !requireProjectAccess(ctx, w, h.DB, project, role) {
		return "", false
	}
	return ns, true
}

func (h *KubernetesHandler) findEnv(ctx context.Context, envName string) (*kube.KusoEnvironment, string) {
	if e, err := h.Kube.GetKusoEnvironment(ctx, h.Namespace, envName); err == nil && e != nil {
		return e, h.Namespace
	}
	projs, err := h.Kube.ListKusoProjects(ctx, h.Namespace)
	if err != nil {
		return nil, ""
	}
	seen := map[string]bool{h.Namespace: true}
	for _, p := range projs {
		ns := p.Spec.Namespace
		if ns == "" || seen[ns] {
			continue
		}
		seen[ns] = true
		if e, err := h.Kube.GetKusoEnvironment(ctx, ns, envName); err == nil && e != nil {
			return e, ns
		}
	}
	return nil, ""
}

// pickStep chooses a reasonable scrape step for the range so the
// resulting series has roughly 60–240 points. Saves the client from
// having to compute this and keeps PromQL responses small.
func pickStep(rangeStr string) string {
	d, err := parseRangeDuration(rangeStr)
	if err != nil {
		return "30s"
	}
	switch {
	case d <= 1*time.Hour:
		return "30s"
	case d <= 6*time.Hour:
		return "2m"
	case d <= 24*time.Hour:
		return "10m"
	case d <= 7*24*time.Hour:
		return "1h"
	default:
		return "6h"
	}
}

// escapePromLabel escapes characters that have meaning inside a PromQL
// label-matcher value. We only need to handle backslashes and double
// quotes since the matcher is wrapped in `"..."`.
func escapePromLabel(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// promQueryRange executes a PromQL `query_range` and returns the
// first series' points as [unixSeconds, value] tuples. Multiple
// series get summed by the query (we always sum() before returning).
func promQueryRange(ctx context.Context, query string, start, end time.Time, step string) ([][2]float64, error) {
	base := promBaseURL
	if v := os.Getenv("KUSO_PROMETHEUS_URL"); v != "" {
		base = v
	}
	q := url.Values{}
	q.Set("query", query)
	q.Set("start", strconv.FormatInt(start.Unix(), 10))
	q.Set("end", strconv.FormatInt(end.Unix(), 10))
	q.Set("step", step)
	u := base + "/api/v1/query_range?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := promHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("prometheus: status %d", resp.StatusCode)
	}
	var body struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Values [][]any `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, err
	}
	if body.Status != "success" || len(body.Data.Result) == 0 {
		return [][2]float64{}, nil
	}
	raw := body.Data.Result[0].Values
	out := make([][2]float64, 0, len(raw))
	for _, p := range raw {
		if len(p) != 2 {
			continue
		}
		t, _ := p[0].(float64)
		vstr, _ := p[1].(string)
		// Prom encodes NaN/+Inf/-Inf as the literal strings "NaN",
		// "+Inf", "-Inf". Go's json.Encode rejects these floats and
		// silently fails the whole response (content-length: 0,
		// status 200, no body). Skip them — for the UI a missing
		// point is identical to "no data" anyway.
		if vstr == "NaN" || vstr == "+Inf" || vstr == "-Inf" {
			continue
		}
		v, err := strconv.ParseFloat(vstr, 64)
		if err != nil {
			continue
		}
		// Defensive: even valid parse can land on NaN if Prom sends
		// e.g. "nan" lowercase. Skip those too.
		if v != v || v > 1e308 || v < -1e308 {
			continue
		}
		out = append(out, [2]float64{t, v})
	}
	return out, nil
}
