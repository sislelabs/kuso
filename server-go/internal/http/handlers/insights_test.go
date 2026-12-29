package handlers

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/db"
	"kuso/server/internal/hostcheck"
)

func TestFillTrafficMergesPortsAndSkipsUnknownEnvs(t *testing.T) {
	t.Parallel()
	svcs := []insightsService{{Project: "a", Service: "web"}}
	byTraefik := map[string]int{"kuso-a-web-production-80@kubernetes": 0, "kuso-a-web-production-http@kubernetes": 0}
	tr := insightsTraffic{
		req: map[string][][2]float64{
			"kuso-a-web-production-80@kubernetes":      {{100, 1}, {700, 2}},
			"kuso-a-web-production-http@kubernetes":    {{100, 1}},
			"kuso-secret-api-production-80@kubernetes": {{100, 50}},
		},
		errs: map[string][][2]float64{
			"kuso-a-web-production-80@kubernetes": {{100, 0.5}},
		},
		p95: map[string][][2]float64{
			"kuso-a-web-production-80@kubernetes":   {{100, 40}},
			"kuso-a-web-production-http@kubernetes": {{100, 90}},
		},
	}
	fillTraffic(svcs, byTraefik, tr)
	s := svcs[0]
	if want := [][2]float64{{100, 120}, {700, 120}}; !reflect.DeepEqual(s.Requests, want) {
		t.Errorf("requests = %v, want %v", s.Requests, want)
	}
	if want := [][2]float64{{100, 25}, {700, 0}}; !reflect.DeepEqual(s.ErrorRate, want) {
		t.Errorf("errorRate = %v, want %v", s.ErrorRate, want)
	}
	if want := [][2]float64{{100, 90}}; !reflect.DeepEqual(s.P95, want) {
		t.Errorf("p95 = %v, want %v", s.P95, want)
	}
}

func TestInsightsCacheServesStaleAndRefreshesOnce(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	insightsFetch = func(ctx context.Context, rg insightsRange, now time.Time) (insightsTraffic, error) {
		n := calls.Add(1)
		if n > 1 {
			<-release
		}
		return insightsTraffic{req: map[string][][2]float64{"v": {{float64(n), 0}}}}, nil
	}
	t.Cleanup(func() {
		insightsFetch = fetchInsightsTraffic
		insightsCache.mu.Lock()
		insightsCache.m, insightsCache.fail = nil, nil
		insightsCache.mu.Unlock()
	})
	rg := insightsRanges["1h"]
	ctx := context.Background()

	if _, err := cachedInsightsTraffic(ctx, "t", rg, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Stale: served at once from the first fetch while one refresh runs.
	later := time.Now().Add(5 * time.Minute)
	for range 3 {
		v, err := cachedInsightsTraffic(ctx, "t", rg, later)
		if err != nil || v.req["v"][0][0] != 1 {
			t.Fatalf("stale read = %v, %v; want the first fetch", v.req, err)
		}
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("fetches = %d, want 2 (one refresh for three stale reads)", got)
	}
}

// One viewer closing the tab must not fail the fetch every other viewer
// is waiting on: the shared fetch runs detached from any one request.
func TestInsightsSharedFetchSurvivesTheFirstCallerLeaving(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	insightsFetch = func(ctx context.Context, rg insightsRange, now time.Time) (insightsTraffic, error) {
		close(started)
		<-release
		if err := ctx.Err(); err != nil {
			return insightsTraffic{}, err
		}
		return insightsTraffic{req: map[string][][2]float64{"v": {{1, 0}}}}, nil
	}
	t.Cleanup(func() {
		insightsFetch = fetchInsightsTraffic
		insightsCache.mu.Lock()
		insightsCache.m, insightsCache.fail = nil, nil
		insightsCache.mu.Unlock()
	})
	rg := insightsRanges["1h"]
	first, cancel := context.WithCancel(context.Background())
	firstErr := make(chan error, 1)
	go func() { _, err := loadInsightsTraffic(first, "leave", rg); firstErr <- err }()
	<-started
	second := make(chan error, 1)
	go func() { _, err := loadInsightsTraffic(context.Background(), "leave", rg); second <- err }()
	time.Sleep(20 * time.Millisecond) // let the second caller join the flight
	cancel()
	close(release)
	if err := <-second; err != nil {
		t.Fatalf("second viewer got %v after the first one left", err)
	}
	<-firstErr
}

// WarmInsights runs loadInsightsTraffic before any page view has
// created the cache map.
func TestInsightsWarmBeforeAnyViewDoesNotPanic(t *testing.T) {
	insightsCache.mu.Lock()
	insightsCache.m, insightsCache.fail = nil, nil
	insightsCache.mu.Unlock()
	insightsFetch = func(ctx context.Context, rg insightsRange, now time.Time) (insightsTraffic, error) {
		return insightsTraffic{}, nil
	}
	t.Cleanup(func() {
		insightsFetch = fetchInsightsTraffic
		insightsCache.mu.Lock()
		insightsCache.m, insightsCache.fail = nil, nil
		insightsCache.mu.Unlock()
	})
	if _, err := loadInsightsTraffic(context.Background(), "24h", insightsRanges["24h"]); err != nil {
		t.Fatal(err)
	}
}

// The p95 query over 6 or 24 hours takes seconds, so a load after a quiet
// spell reads only what the cache is missing.
func TestInsightsReadsOnlyTheStepsItIsMissing(t *testing.T) {
	step := 10 * time.Minute
	rg := insightsRange{time.Hour, step}
	end := time.Now().UTC().Truncate(step)
	at := func(steps int) float64 { return float64(end.Add(time.Duration(steps) * step).Unix()) }
	set := func(prevEnd int, series map[string][][2]float64) {
		insightsCache.mu.Lock()
		defer insightsCache.mu.Unlock()
		insightsCache.fail = nil
		insightsCache.m = map[string]*insightsEntry{"t": {end: end.Add(time.Duration(prevEnd) * step), v: insightsTraffic{req: series}}}
	}
	var asked insightsRange
	insightsFetch = func(_ context.Context, rg insightsRange, end time.Time) (insightsTraffic, error) {
		asked = rg
		var pts [][2]float64
		for s := end.Add(-rg.dur); !s.After(end); s = s.Add(rg.step) {
			pts = append(pts, [2]float64{float64(s.Unix()), 2})
		}
		return insightsTraffic{req: map[string][][2]float64{"web": pts, "new": pts}}, nil
	}
	t.Cleanup(func() {
		insightsFetch = fetchInsightsTraffic
		insightsCache.mu.Lock()
		insightsCache.m, insightsCache.fail = nil, nil
		insightsCache.mu.Unlock()
	})

	set(-2, map[string][][2]float64{
		"web":  {{at(-8), 1}, {at(-6), 1}, {at(-3), 1}, {at(-2), 1}},
		"gone": {{at(-8), 1}},
	})
	got, err := loadInsightsTraffic(context.Background(), "t", rg)
	if err != nil {
		t.Fatal(err)
	}
	if asked.dur != 2*step {
		t.Errorf("asked for %s, want the two missing steps", asked.dur)
	}
	want := map[string][][2]float64{
		"web": {{at(-6), 1}, {at(-3), 1}, {at(-2), 2}, {at(-1), 2}, {at(0), 2}},
		"new": {{at(-2), 2}, {at(-1), 2}, {at(0), 2}},
	}
	if !reflect.DeepEqual(got.req, want) {
		t.Errorf("req = %v, want %v", got.req, want)
	}

	set(-6, map[string][][2]float64{"web": {{at(-6), 1}}})
	if _, err := loadInsightsTraffic(context.Background(), "t", rg); err != nil || asked.dur != rg.dur {
		t.Errorf("a cache as old as the range: asked for %s, %v; want the whole range", asked.dur, err)
	}
}

func TestParseResources(t *testing.T) {
	t.Parallel()
	got := parseResources(map[string]any{
		"requests": map[string]any{"cpu": "500m", "memory": "512Mi"},
		"limits":   map[string]any{"memory": "4Gi"},
	})
	want := &insightsResources{CPURequestMilli: 500, MemRequestBytes: 512 << 20, MemLimitBytes: 4 << 30}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if parseResources(nil) != nil || parseResources(map[string]any{"requests": map[string]any{}}) != nil {
		t.Fatal("unset resources should be nil")
	}
}

func TestCertProblemsOnlyForCallersHosts(t *testing.T) {
	t.Parallel()
	now := time.Now()
	soon := now.Add(3 * 24 * time.Hour)
	later := now.Add(60 * 24 * time.Hour)
	certs := []hostcheck.Cert{
		{Name: "a", DNSNames: []string{"a.example.com"}, Ready: true, NotAfter: &soon},
		{Name: "b", DNSNames: []string{"secret.example.com"}, Ready: true, NotAfter: &soon},
		{Name: "c", DNSNames: []string{"ok.example.com"}, Ready: true, NotAfter: &later},
	}
	got := certProblems(certs, map[string]string{"a.example.com": "a", "ok.example.com": "a"}, now)
	if len(got) != 1 || got[0].Host != "a.example.com" || got[0].Project != "a" {
		t.Fatalf("got %+v", got)
	}
}

func resetPulseTraffic(t *testing.T) {
	t.Cleanup(func() {
		pulseFetch = defaultPulseFetch
		pulseTraffic.mu.Lock()
		pulseTraffic.series, pulseTraffic.err = nil, nil
		pulseTraffic.mu.Unlock()
	})
}

// HTTP-3: with Prometheus degraded, concurrent pulse polls share one
// query, a short-deadline caller returns on its own deadline, and the
// failure is remembered instead of re-queried by every queued caller.
func TestPulseTrafficCoalescesHonoursDeadlineAndCachesFailure(t *testing.T) {
	resetPulseTraffic(t)
	var calls atomic.Int32
	pulseFetch = func(ctx context.Context, now time.Time) (map[string][][2]float64, error) {
		calls.Add(1)
		time.Sleep(300 * time.Millisecond)
		return nil, errors.New("prometheus down")
	}
	now := time.Now()
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	var wg sync.WaitGroup
	start := time.Now()
	var shortTook time.Duration
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = cachedTrafficBySeries(short, now)
		shortTook = time.Since(start)
	}()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := cachedTrafficBySeries(context.Background(), now); err == nil {
				t.Error("want the prometheus error")
			}
		}()
	}
	wg.Wait()
	if took := time.Since(start); took > 600*time.Millisecond {
		t.Errorf("5 callers took %v; want one shared ~300ms query", took)
	}
	if shortTook > 200*time.Millisecond {
		t.Errorf("50ms-deadline caller returned after %v", shortTook)
	}
	if _, err := cachedTrafficBySeries(context.Background(), now); err == nil {
		t.Error("want the cached failure")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("prometheus queried %d times, want 1", got)
	}
}

// Every project has its own namespace; the page must not list
// Certificates once per project per request.
func TestInsightsListsCertificatesOnce(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		hostcheck.GVRCertificates: "CertificateList",
	})
	var c certCache
	for range 3 {
		if _, err := c.list(context.Background(), dyn); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(dyn.Actions()); n != 1 || dyn.Actions()[0].GetNamespace() != "" {
		t.Errorf("3 reads issued %v, want one cluster-wide LIST", dyn.Actions())
	}

	var failing certCache
	dyn.PrependReactor("list", "certificates", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("no such resource")
	})
	dyn.ClearActions()
	for range 3 {
		if _, err := failing.list(context.Background(), dyn); err == nil {
			t.Error("a failed list must not read as no certificates")
		}
	}
	if n := len(dyn.Actions()); n != 1 {
		t.Errorf("3 failing reads issued %d LISTs, want 1", n)
	}
}

func TestSplitFailedBuildsKeepsBumpChecksApart(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	yes, no := true, false
	rec := func(name, service, branch string, min int, check *bool) db.BuildRecord {
		return db.BuildRecord{BuildName: name, Project: "shop", Service: service, Branch: branch, Status: "failed",
			CreatedAt: t0.Add(time.Duration(min) * time.Minute), BuildCheck: check}
	}
	preview := rec("preview", "web", "renovate/major-next", 6, &no)
	preview.PreviewEnv = "shop-web-pr-4"
	envs := []fleetEnv{
		{project: "shop", service: "shop-web", production: true, branch: "main"},
		{project: "shop", service: "shop-web", preview: true, branch: "renovate/major-next"},
		{project: "shop", service: "shop-tools", production: true, branch: "renovate/tracked"},
		{project: "shop", service: "shop-web-staging", branch: "main"},
	}
	builds, bumps := splitFailedBuilds([]db.BuildRecord{
		rec("prod", "web", "main", 1, &no),
		rec("feature", "web", "feature/x", 2, &no),
		rec("check-old", "web", "renovate/lodash", 3, &yes),
		rec("check-new", "web", "renovate/lodash", 4, &yes),
		rec("before-column", "web", "renovate/tsc", 5, nil),
		preview,
		rec("fixed", "web", "renovate/green", 7, &yes),
		rec("tracked", "tools", "renovate/tracked", 8, nil),
		rec("clone", "web-staging", "main", 9, &no),
	}, []db.BuildRecord{rec("green", "web", "renovate/green", 8, &yes)}, envs)

	names := func(bs []insightsFailedBuild) (out []string) {
		for _, b := range bs {
			n := b.Build + "@" + b.Branch
			if b.NonProduction {
				n += " off"
			}
			out = append(out, n)
		}
		return out
	}
	if got, want := names(builds), []string{"clone@main off", "tracked@renovate/tracked", "feature@feature/x off", "prod@main"}; !slices.Equal(got, want) {
		t.Errorf("failed builds = %v, want %v", got, want)
	}
	if got, want := names(bumps), []string{"preview@renovate/major-next off", "before-column@renovate/tsc off", "check-new@renovate/lodash off"}; !slices.Equal(got, want) {
		t.Errorf("failed bumps = %v, want %v", got, want)
	}
}
