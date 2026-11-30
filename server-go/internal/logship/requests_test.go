package logship

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/reqlog"
)

func traefikPod(args ...string) corev1.Pod {
	return corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik-a", Namespace: "traefik", UID: types.UID("u1")},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "traefik", Args: args}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

var accessLogOn = []string{"--accesslog=true", "--accesslog.format=json"}

func access(host, path string, status int, d time.Duration) string {
	return fmt.Sprintf(`{"DownstreamStatus":%d,"Duration":%d,"RequestHost":%q,"RequestMethod":"GET","RequestPath":%q}`, status, d, host, path)
}

func routedEnv(project, service, host string, extra []string, routes ...kube.KusoDomainRoute) kube.KusoEnvironment {
	e := kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{kube.LabelEnv: "production"}}}
	e.Spec.Project, e.Spec.Service, e.Spec.Host, e.Spec.AdditionalHosts, e.Spec.DomainRoutes = project, project+"-"+service, host, extra, routes
	return e
}

type requestFixture struct {
	s      *Shipper
	logs   *fakeLogs
	pods   []corev1.Pod
	stored []db.HTTPRequest
	fail   error
	latest time.Time
}

func newRequestFixture(t *testing.T, envs ...kube.KusoEnvironment) *requestFixture {
	t.Helper()
	f := &requestFixture{logs: &fakeLogs{lines: map[string][]fakeLine{}}, pods: []corev1.Pod{traefikPod(accessLogOn...)}}
	f.s, _ = newTestShipper(f.logs)
	q := f.s.requests
	q.cfg = reqlog.Config{Enabled: true, Slow: time.Second, SampleEvery: 1, MaxPerMin: 600}
	q.pods = func(context.Context) ([]corev1.Pod, error) { return f.pods, nil }
	q.envs = func(context.Context) ([]kube.KusoEnvironment, error) { return envs, nil }
	q.latest = func(context.Context, string, time.Time) (time.Time, error) { return f.latest, nil }
	q.insert = func(_ context.Context, rows []db.HTTPRequest) error {
		if f.fail != nil {
			return f.fail
		}
		f.stored = append(f.stored, rows...)
		return nil
	}
	f.latest = time.Now().UTC().Add(-time.Minute)
	return f
}

func (f *requestFixture) tick(t *testing.T) {
	t.Helper()
	f.s.reconcileRequestStreams(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for {
		busy := false
		f.s.requests.mu.Lock()
		for _, st := range f.s.requests.streams {
			busy = busy || st.active
		}
		f.s.requests.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stream did not end")
		}
		time.Sleep(2 * time.Millisecond)
	}
	f.s.flushRequests(context.Background())
}

func (f *requestFixture) log(age time.Duration, line string) {
	f.logs.add("traefik-a", "traefik", time.Now().UTC().Add(-age), line)
}

// Requests are attributed by host and path, hosts kuso doesn't serve and
// Traefik's own log lines are dropped, and a reconnect stores nothing twice.
func TestRequests_AttributesAndDoesNotRepeat(t *testing.T) {
	t.Parallel()
	worker := routedEnv("alpha", "job", "job.io", nil)
	worker.Spec.Runtime = "worker"
	f := newRequestFixture(t,
		routedEnv("alpha", "web", "shop.io", nil),
		routedEnv("alpha", "api", "api.io", []string{"shop.io"}, kube.KusoDomainRoute{Host: "shop.io", KusoDomainRules: kube.KusoDomainRules{Path: "/api"}}),
		routedEnv("beta", "web", "beta.io", nil), worker)
	f.log(30*time.Second, access("shop.io", "/?session=abc", 500, time.Millisecond))
	f.log(29*time.Second, access("shop.io", "/api/x", 404, time.Millisecond))
	f.log(28*time.Second, `{"level":"error","msg":"boom"}`)
	f.log(27*time.Second, access("dashboard.io", "/", 500, 0))
	f.log(26*time.Second, access("job.io", "/", 500, 0))
	f.log(25*time.Second, access("BETA.io", "/slow", 200, 3*time.Second))
	f.tick(t)
	f.tick(t)

	var got []string
	for _, r := range f.stored {
		got = append(got, fmt.Sprintf("%s %s %s %s%s %d %dms sampled=%v", r.Project, r.Service, r.Env, r.Host, r.Path, r.Status, r.DurationMs, r.Sampled))
	}
	want := []string{
		"alpha alpha-web production shop.io/ 500 1ms sampled=false",
		"alpha alpha-api production shop.io/api/x 404 1ms sampled=false",
		"beta beta-web production beta.io/slow 200 3000ms sampled=false",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stored\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if f.logs.opens != 2 {
		t.Errorf("%d opens, want a reconnect", f.logs.opens)
	}
}

// Nothing is read from Traefik unless its access log is on, kuso's switch
// is on and there is room on disk.
func TestRequests_Gates(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(f *requestFixture){
		"traefik off": func(f *requestFixture) { f.pods = []corev1.Pod{traefikPod()} },
		"kuso off":    func(f *requestFixture) { f.s.requests.cfg.Enabled = false },
		"disk full":   func(f *requestFixture) { f.s.ingestPaused.Store(true) },
		"no env list": func(f *requestFixture) {
			f.s.requests.envs = func(context.Context) ([]kube.KusoEnvironment, error) { return nil, errors.New("down") }
		},
	} {
		f := newRequestFixture(t, routedEnv("alpha", "web", "shop.io", nil))
		f.log(time.Second, access("shop.io", "/", 500, 0))
		set(f)
		f.tick(t)
		if f.logs.opens != 0 || len(f.stored) != 0 {
			t.Errorf("%s: %d opens, %d stored", name, f.logs.opens, len(f.stored))
		}
	}
}

// 404 noise and successes leave room for server errors, one service's flood
// leaves room for another's, and requests use up the service's log budget.
func TestRequests_Budget(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t, routedEnv("alpha", "web", "shop.io", nil), routedEnv("alpha", "api", "api.io", nil))
	f.s.requests.cfg.MaxPerMin = 40
	for i := 0; i < 100; i++ {
		f.log(20*time.Second, access("shop.io", "/", 200, 0))
	}
	for i := 0; i < 100; i++ {
		f.log(19*time.Second, access("shop.io", "/nope", 404, 0))
	}
	for i := 0; i < 100; i++ {
		f.log(18*time.Second, access("shop.io", "/", 502, 0))
	}
	f.log(17*time.Second, access("api.io", "/", 500, 0))
	f.tick(t)
	n := map[string]int{}
	for _, r := range f.stored {
		n[fmt.Sprintf("%s %d", r.Service, r.Status)]++
	}
	want := map[string]int{"alpha-web 200": 10, "alpha-web 404": 20, "alpha-web 502": 10, "alpha-api 500": 1}
	if !reflect.DeepEqual(n, want) {
		t.Errorf("stored %v, want %v", n, want)
	}
	if c := f.s.rateCounts["alpha/alpha-web"]; c != 40 {
		t.Errorf("service log budget used %d, want 40", c)
	}
}

func TestRequests_SamplesSuccesses(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t, routedEnv("alpha", "web", "shop.io", nil))
	f.s.requests.cfg.SampleEvery = 1 << 30
	for i := 0; i < 50; i++ {
		f.log(time.Second, access("shop.io", "/", 200, 0))
	}
	f.log(time.Second, access("shop.io", "/", 503, 0))
	f.tick(t)
	if len(f.stored) != 1 || f.stored[0].Status != 503 {
		t.Errorf("stored %+v", f.stored)
	}
}

// A failed flush keeps the rows for the next one.
func TestRequests_FlushRetry(t *testing.T) {
	t.Parallel()
	f := newRequestFixture(t, routedEnv("alpha", "web", "shop.io", nil))
	f.fail = errors.New("db down")
	f.log(time.Second, access("shop.io", "/", 500, 0))
	f.tick(t)
	f.fail = nil
	f.s.flushRequests(context.Background())
	if len(f.stored) != 1 {
		t.Errorf("%d rows after retry, want 1", len(f.stored))
	}
}

func TestRequestPrune(t *testing.T) {
	t.Parallel()
	if rows, held := sharePrune(requestBudgetShare, 1000, 50, 10); rows != 0 || held != 50 {
		t.Errorf("under budget: %d, %d", rows, held)
	}
	if rows, held := sharePrune(requestBudgetShare, 1000, 200, 10); rows != 11 || held != 100 {
		t.Errorf("over budget: prune %d, hold %d; want 11, 100", rows, held)
	}
	if rows, held := sharePrune(requestBudgetShare, 0, 200, 10); rows != 0 || held != 0 {
		t.Errorf("no budget: %d, %d", rows, held)
	}
}
