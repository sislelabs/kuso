package handlers

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/singleflight"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/client-go/dynamic"

	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/podusage"
)

// insightsRange is one of the page's range presets. The step keeps every
// series at 60-150 points; usage history only goes back podusage.Retention.
type insightsRange struct {
	dur  time.Duration
	step time.Duration
}

var insightsRanges = map[string]insightsRange{
	"1h":  {time.Hour, time.Minute},
	"6h":  {6 * time.Hour, 5 * time.Minute},
	"24h": {24 * time.Hour, 10 * time.Minute},
}

// insightsResponse is GET /api/insights: per-service series for every
// production env the caller can see, plus the deploys in the range.
// Series are [unixSeconds, value]: requests per minute, CPU millicores,
// memory bytes, p95 latency ms, 5xx share of requests in percent.
type insightsResponse struct {
	Range             string    `json:"range"`
	StepSeconds       int       `json:"stepSeconds"`
	Since             time.Time `json:"since"`
	Until             time.Time `json:"until"`
	RequestsAvailable bool      `json:"requestsAvailable"`
	UsageAvailable    bool      `json:"usageAvailable"`
	// UsageSince is the oldest CPU/memory sample held. The history is in
	// memory, so it starts at the server's last restart.
	UsageSince   *time.Time            `json:"usageSince,omitempty"`
	Services     []insightsService     `json:"services"`
	Deploys      []insightsDeploy      `json:"deploys"`
	FailedBuilds []insightsFailedBuild `json:"failedBuilds"`
	// FailedBumps are dependency update branches whose newest build failed.
	// Nothing deploys them, so they are not in FailedBuilds.
	FailedBumps []insightsFailedBuild `json:"failedBumps"`
	// CertProblems are certificates for the caller's hosts that are not
	// Ready, expired, or expire within certWarnDays.
	CertProblems []insightsCertProblem `json:"certProblems"`
}

// insightsResources is one pod's requests and limits; zero is unset.
type insightsResources struct {
	CPURequestMilli int64 `json:"cpuRequestMilli,omitempty"`
	CPULimitMilli   int64 `json:"cpuLimitMilli,omitempty"`
	MemRequestBytes int64 `json:"memRequestBytes,omitempty"`
	MemLimitBytes   int64 `json:"memLimitBytes,omitempty"`
}

type insightsFailedBuild struct {
	Project       string    `json:"project"`
	Service       string    `json:"service"`
	At            time.Time `json:"at"`
	Status        string    `json:"status"`
	CommitMessage string    `json:"commitMessage"`
	Error         string    `json:"error"`
	Branch        string    `json:"branch,omitempty"`
	Build         string    `json:"build,omitempty"`
	// NonProduction: production doesn't deploy this branch.
	NonProduction bool `json:"nonProduction,omitempty"`
}

type insightsCertProblem struct {
	Project string `json:"project"`
	Host    string `json:"host"`
	Problem string `json:"problem"`
}

const (
	certWarnDays    = 14
	maxFailedBuilds = 20
)

type insightsService struct {
	Project   string       `json:"project"`
	Service   string       `json:"service"`
	Env       string       `json:"env"`
	Requests  [][2]float64 `json:"requests"`
	CPU       [][2]float64 `json:"cpu"`
	Memory    [][2]float64 `json:"memory"`
	P95       [][2]float64 `json:"p95"`
	ErrorRate [][2]float64 `json:"errorRate"`
	// Pods is the replica count at the latest usage sample.
	Pods      int                `json:"pods"`
	Resources *insightsResources `json:"resources,omitempty"`
}

type insightsDeploy struct {
	Project       string    `json:"project"`
	Service       string    `json:"service"`
	At            time.Time `json:"at"`
	CommitSha     string    `json:"commitSha"`
	CommitMessage string    `json:"commitMessage"`
}

// insightsTraffic holds the three Traefik range queries for one range
// preset, shared by every caller.
type insightsTraffic struct {
	req, errs, p95 map[string][][2]float64
}

// extend returns t's points in [start, from) followed by those of next,
// which begins at from.
func (t insightsTraffic) extend(next insightsTraffic, start, from time.Time) insightsTraffic {
	join := func(old, next map[string][][2]float64) map[string][][2]float64 {
		out := make(map[string][][2]float64, len(next))
		for label, pts := range old {
			var keep [][2]float64
			for _, p := range pts {
				if p[0] >= float64(start.Unix()) && p[0] < float64(from.Unix()) {
					keep = append(keep, p)
				}
			}
			if len(keep) > 0 {
				out[label] = keep
			}
		}
		for label, pts := range next {
			out[label] = append(out[label], pts...)
		}
		return out
	}
	return insightsTraffic{req: join(t.req, next.req), errs: join(t.errs, next.errs), p95: join(t.p95, next.p95)}
}

// insightsStale is how old a cached result may be and still be served
// at once while a background refresh runs. The p95 histogram query
// alone takes seconds, so page loads shouldn't wait on it.
const insightsStale = 15 * time.Minute

type insightsEntry struct {
	at time.Time
	// end is the last step the series were read up to.
	end        time.Time
	v          insightsTraffic
	refreshing bool
}

type insightsFailure struct {
	at  time.Time
	err error
}

var insightsCache struct {
	mu   sync.Mutex
	m    map[string]*insightsEntry
	fail map[string]insightsFailure
	sf   singleflight.Group
}

// insightsFetch runs the queries; a var so tests can stub Prometheus.
var insightsFetch = fetchInsightsTraffic

func fetchInsightsTraffic(ctx context.Context, rg insightsRange, now time.Time) (insightsTraffic, error) {
	step := rg.step.String()
	win := rateWindow(step)
	start := now.Add(-rg.dur)
	var out insightsTraffic
	g, gctx := errgroup.WithContext(ctx)
	run := func(dst *map[string][][2]float64, q string) {
		g.Go(func() error {
			m, err := promQueryRangeBySeries(gctx, q, "service", start, now, step)
			*dst = m
			return err
		})
	}
	run(&out.req, fmt.Sprintf(`sum by (service) (rate(traefik_service_requests_total[%s]))`, win))
	run(&out.errs, fmt.Sprintf(`sum by (service) (rate(traefik_service_requests_total{code=~"5.."}[%s]))`, win))
	run(&out.p95, fmt.Sprintf(`1000 * histogram_quantile(0.95, sum by (service, le) (rate(traefik_service_request_duration_seconds_bucket[%s])))`, win))
	return out, g.Wait()
}

// cachedInsightsTraffic returns a fresh result, or a stale one (kicking
// off a background refresh), or waits for one fetch shared by every
// concurrent caller.
func cachedInsightsTraffic(ctx context.Context, key string, rg insightsRange, now time.Time) (insightsTraffic, error) {
	insightsCache.mu.Lock()
	if insightsCache.m == nil {
		insightsCache.m = map[string]*insightsEntry{}
	}
	if e := insightsCache.m[key]; e != nil {
		age := now.Sub(e.at)
		if age < pulseTTL {
			insightsCache.mu.Unlock()
			return e.v, nil
		}
		if age < insightsStale {
			if !e.refreshing {
				e.refreshing = true
				go func() {
					bg, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					_, _ = loadInsightsTraffic(bg, key, rg)
				}()
			}
			v := e.v
			insightsCache.mu.Unlock()
			return v, nil
		}
	}
	if f, ok := insightsCache.fail[key]; ok && now.Sub(f.at) < promFailTTL {
		insightsCache.mu.Unlock()
		return insightsTraffic{}, f.err
	}
	insightsCache.mu.Unlock()
	return loadInsightsTraffic(ctx, key, rg)
}

func loadInsightsTraffic(ctx context.Context, key string, rg insightsRange) (insightsTraffic, error) {
	ch := insightsCache.sf.DoChan(key, func() (any, error) {
		// Shared by every caller waiting on key, so it must not die
		// with the request that happened to start it.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		now := time.Now().UTC()
		// Whole steps, so a later read can continue these series.
		end := now.Truncate(rg.step)
		insightsCache.mu.Lock()
		prev := insightsCache.m[key]
		insightsCache.mu.Unlock()
		want := rg
		if prev != nil && end.Sub(prev.end) < rg.dur {
			// Only the steps since, and the last one again: it may have been
			// read before its final scrape.
			want.dur = max(0, end.Sub(prev.end))
		} else {
			prev = nil
		}
		out, err := insightsFetch(fctx, want, end)
		if err == nil && prev != nil {
			out = prev.v.extend(out, end.Add(-rg.dur), end.Add(-want.dur))
		}
		insightsCache.mu.Lock()
		defer insightsCache.mu.Unlock()
		if e := insightsCache.m[key]; e != nil {
			e.refreshing = false
		}
		if err != nil {
			if insightsCache.fail == nil {
				insightsCache.fail = map[string]insightsFailure{}
			}
			insightsCache.fail[key] = insightsFailure{at: now, err: err}
			return insightsTraffic{}, err
		}
		if insightsCache.m == nil {
			insightsCache.m = map[string]*insightsEntry{}
		}
		insightsCache.m[key] = &insightsEntry{at: now, end: end, v: out}
		delete(insightsCache.fail, key)
		return out, nil
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return insightsTraffic{}, res.Err
		}
		return res.Val.(insightsTraffic), nil
	case <-ctx.Done():
		return insightsTraffic{}, ctx.Err()
	}
}

// Insights is GET /api/insights?range=1h|6h|24h.
func (h *ProjectsHandler) Insights(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("range")
	if key == "" {
		key = "24h"
	}
	rg, ok := insightsRanges[key]
	if !ok {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("invalid range %q: use 1h, 6h or 24h", key))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	all, err := h.Svc.List(ctx)
	if err != nil {
		h.fail(w, "insights", err)
		return
	}
	visible, ok := h.filterProjectsForCaller(ctx, w, all)
	if !ok {
		return
	}
	now := time.Now().UTC()
	out := insightsResponse{
		Range:        key,
		StepSeconds:  int(rg.step.Seconds()),
		Since:        now.Add(-rg.dur),
		Until:        now,
		Services:     []insightsService{},
		Deploys:      []insightsDeploy{},
		FailedBuilds: []insightsFailedBuild{},
		FailedBumps:  []insightsFailedBuild{},
		CertProblems: []insightsCertProblem{},
	}
	projects := make(map[string]bool, len(visible))
	namespaces := map[string]struct{}{}
	for i := range visible {
		projects[visible[i].Name] = true
		ns := visible[i].Spec.Namespace
		if ns == "" {
			ns = h.Namespace
		}
		namespaces[ns] = struct{}{}
	}

	var envs []fleetEnv
	if h.Kube != nil {
		// envKey ("<ns>-<env CR>") is how Traefik names the env's backend.
		byTraefik := map[string]int{}
		hostProject := map[string]string{}
		var lerr error
		envs, lerr = h.envs(ctx)
		if lerr != nil {
			h.Logger.Warn("insights: list envs", "err", lerr)
		}
		for i := range envs {
			e := &envs[i]
			if _, ok := namespaces[e.ns]; !ok || !projects[e.project] {
				continue
			}
			for _, host := range e.hosts {
				hostProject[strings.ToLower(host)] = e.project
			}
			if !e.production {
				continue
			}
			for _, svc := range kube.TraefikServices(e.ns, e.name) {
				byTraefik[svc] = len(out.Services)
			}
			out.Services = append(out.Services, insightsService{
				Project:   e.project,
				Service:   strings.TrimPrefix(e.service, e.project+"-"),
				Env:       e.name,
				Resources: e.resources,
				// fillTraffic never runs while Prometheus is down.
				Requests: [][2]float64{}, P95: [][2]float64{}, ErrorRate: [][2]float64{},
			})
		}
		if tr, terr := cachedInsightsTraffic(ctx, key, rg, now); terr != nil {
			h.Logger.Warn("insights: prometheus", "err", terr)
		} else {
			out.RequestsAvailable = true
			fillTraffic(out.Services, byTraefik, tr)
		}
		if h.Kube.Dynamic != nil {
			certs, cerr := h.insightsCerts.list(ctx, h.Kube.Dynamic)
			if cerr != nil && !apierrors.IsNotFound(cerr) { // no cert-manager
				h.Logger.Warn("insights: list certificates", "err", cerr)
			}
			own := make([]hostcheck.Cert, 0, len(certs))
			for _, c := range certs {
				if _, ok := namespaces[c.Namespace]; ok {
					own = append(own, c)
				}
			}
			out.CertProblems = append(out.CertProblems, certProblems(own, hostProject, now)...)
		}
	}
	for i := range out.Services {
		s := &out.Services[i]
		s.CPU, s.Memory = [][2]float64{}, [][2]float64{}
		if h.Usage == nil {
			continue
		}
		hist := h.Usage.History(podusage.Key{Project: s.Project, Service: s.Service, Env: s.Env}, now, min(rg.dur, podusage.Retention), int(rg.dur/rg.step))
		if hist.Since != nil {
			t := time.UnixMilli(*hist.Since).UTC()
			if out.UsageSince == nil || t.Before(*out.UsageSince) {
				out.UsageSince = &t
			}
		}
		if n := len(hist.Samples); n > 0 {
			s.Pods = hist.Samples[n-1].Pods
		}
		for _, p := range hist.Samples {
			t := float64(p.T / 1000)
			s.CPU = append(s.CPU, [2]float64{t, p.CPUMilli})
			s.Memory = append(s.Memory, [2]float64{t, float64(p.MemBytes)})
		}
	}
	out.UsageAvailable = h.Usage != nil
	sort.Slice(out.Services, func(i, j int) bool {
		a, b := out.Services[i], out.Services[j]
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.Service < b.Service
	})

	if h.DB != nil {
		recs, derr := h.DB.ListSucceededBuildRecordsSince(ctx, out.Since)
		if derr != nil {
			h.Logger.Warn("insights: build records", "err", derr)
		}
		// Only deploys of the services on the page: env-group clones
		// (web-staging) build too, but they aren't production.
		shown := make(map[string]bool, len(out.Services))
		for _, s := range out.Services {
			shown[s.Project+"/"+s.Service] = true
		}
		for _, rec := range recs {
			svc := strings.TrimPrefix(rec.Service, rec.Project+"-")
			if rec.PreviewEnv == "" && !isBumpCheck(rec, nil) && projects[rec.Project] && (h.Kube == nil || shown[rec.Project+"/"+svc]) {
				out.Deploys = append(out.Deploys, insightsDeploy{
					Project:       rec.Project,
					Service:       svc,
					At:            rec.CreatedAt.UTC(),
					CommitSha:     rec.CommitSha,
					CommitMessage: firstLine(rec.CommitMessage),
				})
			}
		}
		imgs, ierr := h.DB.ListImageDeploysSince(ctx, out.Since)
		if ierr != nil {
			h.Logger.Warn("insights: image deploys", "err", ierr)
		}
		for _, d := range imgs {
			svc := strings.TrimPrefix(d.Service, d.Project+"-")
			if projects[d.Project] && (h.Kube == nil || shown[d.Project+"/"+svc]) {
				out.Deploys = append(out.Deploys, insightsDeploy{Project: d.Project, Service: svc, At: d.At.UTC(), CommitMessage: "Image " + d.Tag})
			}
		}
		sort.SliceStable(out.Deploys, func(i, j int) bool { return out.Deploys[i].At.After(out.Deploys[j].At) })
		var failed []db.BuildRecord
		for _, status := range []string{"failed", "release-failed"} {
			fr, ferr := h.DB.ListBuildRecordsSince(ctx, out.Since, status)
			if ferr != nil {
				h.Logger.Warn("insights: failed builds", "err", ferr)
			}
			for _, rec := range fr {
				if projects[rec.Project] {
					failed = append(failed, rec)
				}
			}
		}
		out.FailedBuilds, out.FailedBumps = splitFailedBuilds(failed, recs, envs)
	}
	writeJSON(w, http.StatusOK, out)
}

// splitFailedBuilds separates failures of what a service deploys from those
// of dependency update branches, newest first, without the ones a later
// build of the same branch fixed. Of a bump branch only the newest counts.
func splitFailedBuilds(failed, succeeded []db.BuildRecord, envs []fleetEnv) (builds, bumps []insightsFailedBuild) {
	builds, bumps = []insightsFailedBuild{}, []insightsFailedBuild{}
	tracked, hasEnv, prodBranch := map[string]bool{}, map[string]bool{}, map[string]string{}
	for _, e := range envs {
		hasEnv[branchKey(e.project, e.service, "")] = true
		if !e.preview {
			tracked[branchKey(e.project, e.service, e.branch)] = true
		}
		if e.production {
			prodBranch[branchKey(e.project, e.service, "")] = e.branch
		}
	}
	fixedAt := map[string]time.Time{}
	for _, r := range succeeded {
		k := branchKey(r.Project, r.Service, r.Branch)
		if r.CreatedAt.After(fixedAt[k]) {
			fixedAt[k] = r.CreatedAt
		}
	}
	sort.SliceStable(failed, func(i, j int) bool { return failed[i].CreatedAt.After(failed[j].CreatedAt) })
	seenBump := map[string]bool{}
	for _, r := range failed {
		k := branchKey(r.Project, r.Service, r.Branch)
		if fixedAt[k].After(r.CreatedAt) {
			continue
		}
		svcKey := branchKey(r.Project, r.Service, "")
		prod, hasProd := prodBranch[svcKey]
		b := insightsFailedBuild{
			Project:       r.Project,
			Service:       strings.TrimPrefix(r.Service, r.Project+"-"),
			Branch:        r.Branch,
			Build:         r.BuildName,
			At:            r.CreatedAt.UTC(),
			Status:        r.Status,
			CommitMessage: firstLine(r.CommitMessage),
			Error:         firstLine(r.ErrorMessage),
			NonProduction: r.PreviewEnv != "" || (r.TargetEnv != "" && r.TargetEnv != "production") ||
				(hasEnv[svcKey] && !hasProd) || (prod != "" && r.Branch != "" && r.Branch != prod),
		}
		switch {
		case isBumpCheck(r, tracked), kube.IsBumpBranch(r.Branch) && r.PreviewEnv != "" && !tracked[k]:
			if !seenBump[k] && len(bumps) < maxFailedBuilds {
				bumps = append(bumps, b)
			}
			seenBump[k] = true
		case len(builds) < maxFailedBuilds:
			builds = append(builds, b)
		}
	}
	return builds, bumps
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

// fillTraffic maps Traefik's per-backend series onto services. An env
// can have one backend per port: requests and 5xx add up, p95 takes the
// slowest port. Requests become per-minute and 5xx a percentage.
func fillTraffic(svcs []insightsService, byTraefik map[string]int, tr insightsTraffic) {
	sum := func(a, b float64) float64 { return a + b }
	req := mergeByService(tr.req, byTraefik, sum)
	errs := mergeByService(tr.errs, byTraefik, sum)
	p95 := mergeByService(tr.p95, byTraefik, math.Max)
	for i := range svcs {
		s := &svcs[i]
		for _, t := range sortedTimes(req[i]) {
			rps := req[i][t]
			s.Requests = append(s.Requests, [2]float64{t, rps * 60})
			pct := 0.0
			if rps > 0 {
				pct = errs[i][t] / rps * 100
			}
			s.ErrorRate = append(s.ErrorRate, [2]float64{t, pct})
		}
		for _, t := range sortedTimes(p95[i]) {
			s.P95 = append(s.P95, [2]float64{t, p95[i][t]})
		}
	}
}

func mergeByService(series map[string][][2]float64, byTraefik map[string]int, merge func(a, b float64) float64) map[int]map[float64]float64 {
	out := map[int]map[float64]float64{}
	for label, pts := range series {
		i, ok := byTraefik[label]
		if !ok {
			continue
		}
		m := out[i]
		if m == nil {
			m = map[float64]float64{}
			out[i] = m
		}
		for _, p := range pts {
			if old, seen := m[p[0]]; seen {
				m[p[0]] = merge(old, p[1])
			} else {
				m[p[0]] = p[1]
			}
		}
	}
	return out
}

func sortedTimes(m map[float64]float64) []float64 {
	ks := make([]float64, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Float64s(ks)
	return ks
}

// certProblems keeps the certificates that cover one of the caller's
// hosts and have something wrong with them, one row per host.
// certCacheTTL is how long /api/insights reuses the cluster's Certificates.
const certCacheTTL = time.Minute

// certCache holds every Certificate in the cluster, or the error of the
// last attempt to list them. Zero value is ready to use.
type certCache struct {
	mu    sync.Mutex
	at    time.Time
	certs []hostcheck.Cert
	err   error
	sf    singleflight.Group
}

func (c *certCache) list(ctx context.Context, dyn dynamic.Interface) ([]hostcheck.Cert, error) {
	c.mu.Lock()
	if !c.at.IsZero() && time.Since(c.at) < certCacheTTL {
		defer c.mu.Unlock()
		return c.certs, c.err
	}
	c.mu.Unlock()
	v, err, _ := c.sf.Do("", func() (any, error) {
		// Shared by every waiter: it must not die with one request.
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		certs, err := hostcheck.ListCertificates(fctx, dyn)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.at, c.certs, c.err = time.Now(), certs, err
		return certs, err
	})
	certs, _ := v.([]hostcheck.Cert)
	return certs, err
}

func certProblems(certs []hostcheck.Cert, hostProject map[string]string, now time.Time) []insightsCertProblem {
	var out []insightsCertProblem
	for _, c := range certs {
		problem, bad := hostcheck.CertProblem(c, now, certWarnDays)
		if !bad {
			continue
		}
		for _, name := range c.DNSNames {
			if p, ok := hostProject[strings.ToLower(name)]; ok {
				out = append(out, insightsCertProblem{Project: p, Host: name, Problem: problem})
			}
		}
	}
	return out
}

// parseResources reads a k8s ResourceRequirements-shaped map. nil when
// nothing is set, so the chart default (no requests or limits) reads as
// unknown rather than zero.
func parseResources(m map[string]any) *insightsResources {
	if len(m) == 0 {
		return nil
	}
	get := func(section, key string, milli bool) int64 {
		sec, _ := m[section].(map[string]any)
		v, ok := sec[key]
		if !ok {
			return 0
		}
		q, err := resource.ParseQuantity(fmt.Sprint(v))
		if err != nil {
			return 0
		}
		if milli {
			return q.MilliValue()
		}
		return q.Value()
	}
	r := &insightsResources{
		CPURequestMilli: get("requests", "cpu", true),
		CPULimitMilli:   get("limits", "cpu", true),
		MemRequestBytes: get("requests", "memory", false),
		MemLimitBytes:   get("limits", "memory", false),
	}
	if *r == (insightsResources{}) {
		return nil
	}
	return r
}

// WarmInsights fills the traffic cache of every range shortly after boot,
// one at a time, so no visitor waits on a whole range: from then on a load
// reads only the steps since the last one.
func WarmInsights() {
	time.AfterFunc(20*time.Second, func() {
		for _, key := range []string{"24h", "6h", "1h"} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			_, _ = loadInsightsTraffic(ctx, key, insightsRanges[key])
			cancel()
		}
	})
}
