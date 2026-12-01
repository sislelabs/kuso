package handlers

import (
	"context"
	"fmt"
	"math"
	"slices"
	"time"

	"kuso/server/internal/kube"
)

// trafficTotals are counts over the whole range, not sums of the drawn points.
type trafficTotals struct {
	// Requests is an estimate: Prometheus extrapolates between scrapes.
	Requests float64 `json:"requests"`
	Errors   float64 `json:"errors5xx"`
}

// firstBucketMs is the smallest bucket of Traefik's latency histogram: a
// quantile at or under it only says "faster than this".
const firstBucketMs = 100

// errorRateQuery is the 5xx share of requests; no sample where there were none.
func errorRateQuery(matcher, win string) string {
	return fmt.Sprintf(
		`(sum(rate(traefik_service_requests_total{service=~"%s",code=~"5.."}[%s])) or vector(0)) `+
			`/ sum(rate(traefik_service_requests_total{service=~"%s"}[%s]))`,
		matcher, win, matcher, win)
}

func envTrafficTotals(ctx context.Context, matcher string, rng time.Duration) (trafficTotals, error) {
	win := fmt.Sprintf("%ds", int(rng.Seconds()))
	all, err := promInstantCount(ctx, fmt.Sprintf(`sum(increase(traefik_service_requests_total{service=~"%s"}[%s]))`, matcher, win))
	if err != nil {
		return trafficTotals{}, err
	}
	errs, err := promInstantCount(ctx, fmt.Sprintf(`sum(increase(traefik_service_requests_total{service=~"%s",code=~"5.."}[%s]))`, matcher, win))
	if err != nil {
		return trafficTotals{}, err
	}
	out := trafficTotals{Requests: all, Errors: errs}
	for _, v := range []*float64{&out.Requests, &out.Errors} {
		if math.IsNaN(*v) || math.IsInf(*v, 0) {
			*v = 0
		}
	}
	return out, nil
}

// loggedErrors are the env's 5xx answers per step from the request log.
func (h *KubernetesHandler) loggedErrors(ctx context.Context, env *kube.KusoEnvironment, start time.Time, step time.Duration) (map[int64]int, error) {
	if h.DB == nil || env == nil || env.Spec.Service == "" || env.Labels[kube.LabelEnv] == "" {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return h.DB.AsLogDB().CountServerErrors(ctx, env.Spec.Project, env.Spec.Service, env.Labels[kube.LabelEnv], start, step)
}

// addUnroutedErrors adds the 5xx the ingress answered itself. Traefik counts
// per backend server, so a request it had no server for (every pod of the
// service gone) is in its access log but in no counter.
func addUnroutedErrors(requests, errors [][2]float64, totals *trafficTotals, logged map[int64]int, step, win time.Duration) (outReq, outErr [][2]float64) {
	total := 0
	for _, n := range logged {
		total += n
	}
	if total == 0 {
		return requests, errors
	}
	if totals != nil && float64(total) > totals.Errors {
		totals.Requests += float64(total) - totals.Errors
		totals.Errors = float64(total)
	}
	stepSec, winSec := int64(step.Seconds()), win.Seconds()
	rateAt := func(t int64) float64 {
		n := 0
		for at, c := range logged {
			if at > t-int64(winSec) && at <= t {
				n += c
			}
		}
		return float64(n) / winSec
	}
	req, share := map[int64]float64{}, map[int64]float64{}
	for _, p := range requests {
		req[int64(p[0])] = p[1]
	}
	for _, p := range errors {
		share[int64(p[0])] = p[1]
	}
	// The points Prometheus would have had: its grid when it drew any, else
	// the log's own steps.
	ts := map[int64]bool{}
	for t := range req {
		ts[t] = true
	}
	offset := int64(0)
	for t := range req {
		offset = t % stepSec
		break
	}
	for at := range logged {
		for t := at - at%stepSec + offset; t <= at+int64(winSec); t += stepSec {
			if t >= at && t <= time.Now().Unix() {
				ts[t] = true
			}
		}
	}
	for t := range ts {
		errRate := req[t] * share[t]
		extra := rateAt(t) - errRate
		if extra <= 0 {
			continue
		}
		req[t] += extra
		share[t] = (errRate + extra) / req[t]
	}
	sorted := func(m map[int64]float64) [][2]float64 {
		out := make([][2]float64, 0, len(m))
		for t, v := range m {
			out = append(out, [2]float64{float64(t), v})
		}
		slices.SortFunc(out, func(a, b [2]float64) int { return int(a[0] - b[0]) })
		return out
	}
	return sorted(req), sorted(share)
}
