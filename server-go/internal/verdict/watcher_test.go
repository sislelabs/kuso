package verdict

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"kuso/server/internal/audit"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

type fakeCluster struct {
	envs     []Env
	restarts int

	nodeRestarted bool
}

func (f *fakeCluster) Envs(context.Context) ([]Env, error) { return f.envs, nil }
func (f *fakeCluster) PodHealth(context.Context, string, string, time.Time) (Health, bool) {
	return Health{Restarts: f.restarts, NodeRestarted: f.nodeRestarted}, true
}

type memStore struct {
	rows []db.DeployVerdict
}

func (m *memStore) LatestDeployVerdicts(context.Context) (map[string]db.DeployVerdict, error) {
	out := map[string]db.DeployVerdict{}
	for _, r := range m.rows {
		k := r.Namespace + "/" + r.EnvName
		if cur, ok := out[k]; !ok || r.ServingSince.After(cur.ServingSince) {
			out[k] = r
		}
	}
	return out, nil
}

func (m *memStore) InsertDeployVerdict(_ context.Context, v *db.DeployVerdict) (bool, error) {
	for _, r := range m.rows {
		if r.Namespace == v.Namespace && r.EnvName == v.EnvName && r.ServingSince.Equal(v.ServingSince) {
			v.ID = r.ID
			return false, nil
		}
	}
	v.ID = int64(len(m.rows) + 1)
	m.rows = append(m.rows, *v)
	return true, nil
}

func (m *memStore) DecideDeployVerdict(_ context.Context, v db.DeployVerdict) (bool, error) {
	for i := range m.rows {
		if m.rows[i].ID == v.ID && m.rows[i].State == StateWatching {
			guard, detail := m.rows[i].Guard, m.rows[i].GuardDetail
			m.rows[i] = v
			m.rows[i].Guard, m.rows[i].GuardDetail = guard, detail
			return true, nil
		}
	}
	return false, nil
}

func (m *memStore) SetDeployVerdictGuard(_ context.Context, id int64, guard, detail string) error {
	m.rows[id-1].Guard, m.rows[id-1].GuardDetail = guard, detail
	return nil
}

func (m *memStore) PruneDeployVerdicts(context.Context, time.Time) (int64, error) { return 0, nil }

func (m *memStore) SupersedeDeployVerdicts(_ context.Context, namespace, envName string, servingSince time.Time, state, summary string, at time.Time) error {
	for i := range m.rows {
		r := &m.rows[i]
		if r.Namespace == namespace && r.EnvName == envName && r.ServingSince.Before(servingSince) && r.State == StateWatching {
			r.State, r.Summary, r.DecidedAt = state, summary, at
		}
	}
	return nil
}

func (m *memStore) NewErrorFingerprints(context.Context, string, string, string, db.ReplicaSetRef, time.Time, time.Time, time.Duration, int) ([]db.NewErrorGroup, error) {
	return nil, nil
}

type fakeRequests struct{ current, baseline []db.RequestSample }

func (f *fakeRequests) RequestSamples(_ context.Context, _, _, _ string, from, _ time.Time, _ int) ([]db.RequestSample, error) {
	if from.Before(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) {
		return f.baseline, nil
	}
	return f.current, nil
}

type fakeActions struct {
	reverts []db.DeployVerdict
	marked  []string
}

func (f *fakeActions) Revert(_ context.Context, v db.DeployVerdict) (string, error) {
	f.reverts = append(f.reverts, v)
	return "image", nil
}

func (f *fakeActions) MarkCheckFailed(_ context.Context, _, build, _ string) error {
	f.marked = append(f.marked, build)
	return nil
}

type events []notify.Event

func (e *events) Emit(ev notify.Event) { *e = append(*e, ev) }

type audits []audit.Entry

func (a *audits) Log(_ context.Context, e audit.Entry) { *a = append(*a, e) }

type reports []db.DeployVerdict

func (r *reports) Report(_ context.Context, _ Env, v db.DeployVerdict) { *r = append(*r, v) }

type rig struct {
	w       *Watcher
	cluster *fakeCluster
	store   *memStore
	reqs    *fakeRequests
	acts    *fakeActions
	sent    *events
	audit   *audits
	reports *reports
	now     time.Time
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{cluster: &fakeCluster{}, store: &memStore{}, acts: &fakeActions{}, sent: &events{}, audit: &audits{}, reports: &reports{},
		now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	ok := func(n int) []db.RequestSample {
		var out []db.RequestSample
		for range n {
			out = append(out, db.RequestSample{Status: 200, DurationMs: 50})
		}
		return out
	}
	r.reqs = &fakeRequests{current: ok(100), baseline: ok(300)}
	r.w = &Watcher{Cluster: r.cluster, DB: r.store, Requests: r.reqs, Actions: r.acts, Notify: r.sent, Audit: r.audit, Reporter: r.reports,
		SampleEvery: 1, Now: func() time.Time { return r.now }}
	return r
}

func env(build, image string, servingSince time.Time) Env {
	return Env{Namespace: "kuso", Name: "shop-web-production", Project: "shop", Service: "web", ServiceFQN: "shop-web",
		Group: "production", Build: build, Image: image, ServingSince: servingSince, Desired: 1}
}

func (r *rig) tick(e ...Env) {
	r.cluster.envs = e
	r.w.Tick(context.Background())
}

func (r *rig) row(i int) db.DeployVerdict { return r.store.rows[i] }

func TestWatcherBaselineThenHealthy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	if len(r.store.rows) != 1 || r.row(0).State != StateBaseline || len(*r.sent) != 0 {
		t.Fatalf("first rollout seen: rows %+v, events %d", r.store.rows, len(*r.sent))
	}
	r.now = r.now.Add(time.Hour)
	deploy := env("b2", "reg/web:2", r.now)
	r.tick(deploy)
	if got := r.row(1); got.State != StateWatching || got.PreviousBuild != "b1" || got.PreviousImage != "reg/web:1" {
		t.Fatalf("second rollout: %+v", got)
	}
	r.now = r.now.Add(time.Minute)
	r.tick(deploy)
	if r.row(1).State != StateWatching {
		t.Fatal("decided before the window ended")
	}
	r.now = r.now.Add(90 * time.Second)
	r.tick(deploy)
	r.tick(deploy)
	if got := r.row(1); got.State != StateHealthy {
		t.Fatalf("after the window: %s %s", got.State, got.Summary)
	}
	if len(*r.sent) != 1 || (*r.sent)[0].Type != notify.EventDeployVerified || !strings.Contains((*r.sent)[0].Title, "Healthy") {
		t.Fatalf("events %+v, want one healthy", *r.sent)
	}
	if len(r.acts.reverts) != 0 {
		t.Fatal("a healthy deploy was reverted")
	}
}

// regress runs a deploy of b2 after b1 that restarts in its window.
func (r *rig) regress(e Env) {
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Hour)
	e.ServingSince = r.now
	r.tick(e)
	r.cluster.restarts = 2
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
}

func TestWatcherGuardGoesBack(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b2", "reg/web:2", time.Time{})
	e.Verify = &kube.KusoServiceVerify{Guard: true}
	r.regress(e)
	got := r.row(1)
	if got.State != StateRegressed || got.Guard != GuardReverted || len(r.acts.reverts) != 1 {
		t.Fatalf("regressed with the guard on: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if len(*r.audit) != 1 || (*r.audit)[0].Action != "environment.guard_revert" {
		t.Errorf("audit %+v", *r.audit)
	}
	ev := (*r.sent)[0]
	if ev.Type != notify.EventDeployRegressed || ev.Severity != "error" || !strings.Contains(ev.Description, "went back to build b1") {
		t.Errorf("event %+v", ev)
	}
	if len(r.acts.marked) != 0 {
		t.Error("a regression without a failed check marked the build release-failed")
	}

	// The revert's own rollout: b1 again. It regresses too (the outage
	// wasn't the code); the guard must not flip back to b2.
	r.now = r.now.Add(time.Minute)
	back := env("b1", "reg/web:1", r.now)
	back.Verify = e.Verify
	r.tick(back)
	if got := r.row(2); got.Guard != GuardIsRevert {
		t.Fatalf("revert rollout: %+v", got)
	}
	r.now = r.now.Add(3 * time.Minute)
	r.tick(back)
	if got := r.row(2); got.State != StateRegressed || got.Guard != GuardHeld || len(r.acts.reverts) != 1 {
		t.Fatalf("the guard reverted its own revert: %+v reverts=%d", got, len(r.acts.reverts))
	}
}

func TestWatcherGuardOffOnlyTells(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.regress(env("b2", "reg/web:2", time.Time{}))
	if got := r.row(1); got.State != StateRegressed || got.Guard != "" || len(r.acts.reverts) != 0 {
		t.Fatalf("guard off: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if d := (*r.sent)[0].Description; !strings.Contains(d, "kuso build rollback shop web --previous") {
		t.Errorf("no rollback command in %q", d)
	}
}

func TestWatcherNeverRevertsPastAReleaseHook(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b2", "reg/web:2", time.Time{})
	e.Verify, e.ReleaseHook = &kube.KusoServiceVerify{Guard: true}, true
	r.regress(e)
	got := r.row(1)
	if got.Guard != GuardHeld || len(r.acts.reverts) != 0 || !strings.Contains(got.GuardDetail, "release hook") || !strings.Contains(got.GuardDetail, "kuso build rollback shop web --previous") {
		t.Fatalf("release hook: %+v reverts=%d", got, len(r.acts.reverts))
	}
}

func TestWatcherFailedCheckGoesBackAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var asked []string
	r.w.Checker = Checker{Do: func(req *http.Request) (*http.Response, error) {
		asked = append(asked, req.URL.String())
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	}}
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Hour)
	e := env("b2", "reg/web:2", r.now)
	e.Verify = &kube.KusoServiceVerify{Checks: []kube.KusoVerifyCheck{{Path: "/checkout"}}}
	r.tick(e)
	got := r.row(1)
	if got.State != StateRegressed || !strings.Contains(got.Summary, "GET /checkout answered 500, expected 200") {
		t.Fatalf("a failed check didn't decide at once: %+v", got)
	}
	if len(asked) != 1 || asked[0] != "http://shop-web-production.kuso.svc.cluster.local/checkout" {
		t.Errorf("checked %v", asked)
	}
	if len(r.acts.reverts) != 1 || got.Guard != GuardReverted {
		t.Errorf("a failed check went back without the guard: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if len(r.acts.marked) != 1 || r.acts.marked[0] != "b2" {
		t.Errorf("build not marked release-failed: %v", r.acts.marked)
	}
	if len(*r.reports) != 1 || (*r.reports)[0].State != StateRegressed {
		t.Errorf("an at-once failure reported %+v, want only the regressed verdict", *r.reports)
	}
}

func TestWatcherPreviewReportsWithoutNotifying(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b2", "reg/web:2", time.Time{})
	e.Name, e.Group, e.Preview, e.PRNumber, e.HeadRef = "shop-web-pr-7", "preview-pr-7", true, 7, "renovate/next-15.x"
	e.Verify = &kube.KusoServiceVerify{Guard: true}
	base := e
	base.Build, base.Image, base.ServingSince = "b1", "reg/web:1", r.now.Add(-time.Hour)
	r.tick(base)
	*r.reports = nil // the earlier rollout is reported too; only b2 matters here
	r.now = r.now.Add(time.Hour)
	e.ServingSince = r.now
	r.tick(e)
	r.cluster.restarts = 1
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
	if len(*r.sent) != 0 || len(*r.reports) != 2 || len(r.acts.reverts) != 0 {
		t.Fatalf("preview: events=%d reports=%d reverts=%d", len(*r.sent), len(*r.reports), len(r.acts.reverts))
	}
	if (*r.reports)[0].State != StateWatching || (*r.reports)[1].State != StateRegressed {
		t.Errorf("reports %s then %s, want watching then regressed", (*r.reports)[0].State, (*r.reports)[1].State)
	}
}

func bumpPreview(build, image string, servingSince time.Time) Env {
	e := env(build, image, servingSince)
	e.Name, e.Group, e.Preview, e.PRNumber, e.HeadRef = "shop-web-pr-7", "preview-pr-7", true, 7, "renovate/next-15.x"
	return e
}

func TestWatcherStart_ReportsWatching(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.tick(bumpPreview("b1", "reg/web:1", r.now.Add(-time.Hour)))
	*r.reports = nil
	r.now = r.now.Add(time.Hour)
	r.tick(bumpPreview("b2", "reg/web:2", r.now))
	if len(*r.reports) != 1 || (*r.reports)[0].State != StateWatching || (*r.reports)[0].Build != "b2" {
		t.Fatalf("reports %+v, want one watching report for b2", *r.reports)
	}
}

func TestWatcherStart_NoWatchingReportOutsideBumpPreviews(t *testing.T) {
	t.Parallel()
	preview := func(build, image string, since time.Time) Env {
		e := bumpPreview(build, image, since)
		e.HeadRef = "feature/x"
		return e
	}
	for name, mk := range map[string]func(string, string, time.Time) Env{"production": env, "non-bump preview": preview} {
		r := newRig(t)
		r.tick(mk("b1", "reg/web:1", r.now.Add(-time.Hour)))
		r.now = r.now.Add(time.Hour)
		r.tick(mk("b2", "reg/web:2", r.now))
		if len(*r.reports) != 0 {
			t.Errorf("%s: reports %+v, want none while watching", name, *r.reports)
		}
	}
}

func TestEnvOf_HeadRef(t *testing.T) {
	t.Parallel()
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Image: &kube.KusoImage{},
		PullRequest: &kube.KusoPullRequest{Number: 7, HeadRef: "renovate/next-15.x"}}}
	if got := EnvOf(e, nil, time.Time{}, 1); got.HeadRef != "renovate/next-15.x" || got.PRNumber != 7 {
		t.Fatalf("EnvOf = %+v", got)
	}
}

func TestWatcherBumpPreviewFailedCheckReportsOnlyTheVerdict(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.w.Checker = Checker{Do: func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 500, Body: http.NoBody}, nil
	}}
	r.tick(bumpPreview("b1", "reg/web:1", r.now.Add(-time.Hour)))
	*r.reports = nil
	r.now = r.now.Add(time.Hour)
	e := bumpPreview("b2", "reg/web:2", r.now)
	e.Verify = &kube.KusoServiceVerify{Checks: []kube.KusoVerifyCheck{{Path: "/checkout"}}}
	r.tick(e)
	if len(*r.reports) != 1 || (*r.reports)[0].State != StateRegressed {
		t.Fatalf("an at-once failure reported %+v, want only the regressed verdict", *r.reports)
	}
}

func TestWatcherStart_StaleBumpPreviewFailsClosed(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := bumpPreview("b1", "reg/web:1", r.now.Add(-time.Hour))
	r.tick(e)
	r.tick(e)
	if got := r.row(0); got.State != StateBaseline || got.Summary != MissedRolloutSummary {
		t.Fatalf("stale bump preview recorded as %s %q, want baseline with the missed-rollout summary", got.State, got.Summary)
	}
	if len(*r.reports) != 1 || (*r.reports)[0].State != StateBaseline {
		t.Fatalf("reports %+v, want one baseline report", *r.reports)
	}
	if CommitState(StateBaseline) != "failure" {
		t.Errorf("baseline posts %s, want failure", CommitState(StateBaseline))
	}
}

func TestWatcherStart_StaleNonBumpBaselineNotReported(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	if got := r.row(0); got.State != StateBaseline || len(*r.reports) != 0 {
		t.Fatalf("state %s reports %d, want baseline and no report", got.State, len(*r.reports))
	}
}

// deadlineStore refuses an expired context, as database/sql does.
type deadlineStore struct{ *memStore }

func (s deadlineStore) NewErrorFingerprints(ctx context.Context, project, svc, env string, rs db.ReplicaSetRef, from, to time.Time, lookback time.Duration, limit int) ([]db.NewErrorGroup, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.memStore.NewErrorFingerprints(ctx, project, svc, env, rs, from, to, lookback, limit)
}

// A version that accepts connections and never answers used up the whole
// tick, so it was never judged and no other environment was looked at.
func TestWatcherHungVersionGoesBackAndStarvesNobody(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.w.DB = deadlineStore{r.store}
		r.w.Checker = Checker{Do: func(req *http.Request) (*http.Response, error) {
			<-req.Context().Done()
			return nil, req.Context().Err()
		}}
		zed := func(build, image string, since time.Time) Env {
			e := env(build, image, since)
			e.Name, e.Service, e.ServiceFQN = "shop-zed-production", "zed", "shop-zed"
			return e
		}
		r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)), zed("z1", "reg/zed:1", r.now.Add(-time.Hour)))
		r.now = r.now.Add(time.Hour)
		web := env("b2", "reg/web:2", r.now)
		web.Verify = &kube.KusoServiceVerify{Checks: []kube.KusoVerifyCheck{{Path: "/a", TimeoutSeconds: 30}, {Path: "/b"}, {Path: "/c"}}}
		began := time.Now()
		r.tick(web, zed("z2", "reg/zed:2", r.now))
		if took := time.Since(began); took > 30*time.Second {
			t.Errorf("the tick took %s, want the slowest check's 30s", took)
		}
		got := map[string]db.DeployVerdict{}
		for _, v := range r.store.rows {
			got[v.Build] = v
		}
		if v := got["b2"]; v.State != StateRegressed || v.Guard != GuardReverted || len(r.acts.reverts) != 1 {
			t.Errorf("hung version: %+v, %d reverts", v, len(r.acts.reverts))
		}
		if got["z2"].State != StateWatching {
			t.Errorf("the other service's deploy: %+v, want it recorded", got["z2"])
		}
	})
}

func TestWatcherTakesUpTheLongestUntouchedFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.w.defaults()
	r.cluster.envs = nil
	for i := range 3 {
		e := env("b1", "reg/web:1", r.now.Add(-time.Duration(i)*time.Minute))
		e.Name = fmt.Sprintf("shop-web-%d", i)
		r.cluster.envs = append(r.cluster.envs, e)
	}
	r.w.tried = map[string]time.Time{"kuso/shop-web-2": r.now}
	due, _ := r.w.due(context.Background())
	var got []string
	for _, d := range due {
		got = append(got, d.Name)
	}
	if want := "shop-web-1 shop-web-0 shop-web-2"; strings.Join(got, " ") != want {
		t.Errorf("order %v, want %s", got, want)
	}
}

func TestWatcherInconclusiveNotifiesNobody(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.w.RequestLog = func(context.Context) bool { return false }
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Hour)
	e := env("b2", "reg/web:2", r.now)
	r.tick(e)
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
	if got := r.row(1); got.State != StateInconclusive || len(*r.sent) != 0 || len(*r.reports) != 1 {
		t.Fatalf("%s: %d notifications, %d reports; want inconclusive, none, one", got.State, len(*r.sent), len(*r.reports))
	}
}

func TestWatcherNodeRestartRevertsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	e := env("b2", "reg/web:2", r.now)
	e.Verify = &kube.KusoServiceVerify{Guard: true}
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Hour)
	e.ServingSince = r.now
	r.tick(e)
	r.cluster.nodeRestarted = true
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e)
	if got := r.row(1); got.State != StateInconclusive || !NodeRestarted(got) {
		t.Errorf("verdict = %s %q, want inconclusive for the node restart", got.State, got.Summary)
	}
	if len(r.acts.reverts) != 0 {
		t.Error("a node restart rolled the deploy back")
	}
}
