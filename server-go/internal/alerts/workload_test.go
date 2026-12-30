package alerts

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

var wlNow = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)

func ctrStatus(name string, restarts int32, lastEnded time.Time, waiting string) corev1.ContainerStatus {
	cs := corev1.ContainerStatus{Name: name, RestartCount: restarts}
	if !lastEnded.IsZero() {
		cs.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{FinishedAt: metav1.NewTime(lastEnded)}
	}
	if waiting != "" {
		cs.State.Waiting = &corev1.ContainerStateWaiting{Reason: waiting}
	}
	return cs
}

func podWith(cs ...corev1.ContainerStatus) *corev1.Pod {
	return &corev1.Pod{Status: corev1.PodStatus{ContainerStatuses: cs}}
}

func TestCrashloopFinding(t *testing.T) {
	t.Parallel()
	envs := []envTarget{
		{name: "shop-api-production", project: "shop", service: "api", env: "production"},
		{name: "shop-web-production", project: "shop", service: "web", env: "production"},
		{name: "shop-worker-production", project: "shop", service: "worker", env: "production"},
		{name: "shop-old-production", project: "shop", service: "old", env: "production"},
	}
	pods := map[string][]*corev1.Pod{
		// backing off right now: fires regardless of count
		"shop-api-production": {podWith(ctrStatus("app", 1, wlNow.Add(-time.Hour), "CrashLoopBackOff"))},
		// healthy
		"shop-web-production": {podWith(ctrStatus("app", 0, time.Time{}, ""))},
		// 4 restarts, the last one 2m ago: fires
		"shop-worker-production": {podWith(ctrStatus("app", 4, wlNow.Add(-2*time.Minute), ""))},
		// 9 restarts but the last one was a day ago: settled, no fire
		"shop-old-production": {podWith(ctrStatus("app", 9, wlNow.Add(-24*time.Hour), ""))},
	}
	f := crashloopFinding(envs, pods, 3, 5*time.Minute, wlNow)
	want := []string{"shop-api-production", "shop-worker-production"}
	if strings.Join(f.targets, ",") != strings.Join(want, ",") {
		t.Fatalf("targets = %v, want %v", f.targets, want)
	}
	if !strings.Contains(f.details["shop-api-production"], "CrashLoopBackOff") {
		t.Errorf("detail = %q", f.details["shop-api-production"])
	}
}

func build(name, project, svc, phase string, completed time.Time) kube.KusoBuild {
	b := kube.KusoBuild{}
	b.Name = name
	b.Spec.Project = project
	b.Spec.Service = project + "-" + svc
	b.Annotations = map[string]string{annBuildPhase: phase, annBuildCompletedAt: completed.Format(time.RFC3339)}
	return b
}

func TestDeployFailedFinding(t *testing.T) {
	t.Parallel()
	builds := []kube.KusoBuild{
		build("api-1", "shop", "api", "succeeded", wlNow.Add(-time.Hour)),
		build("api-2", "shop", "api", "failed", wlNow.Add(-2*time.Minute)),
		build("web-1", "shop", "web", "failed", wlNow.Add(-time.Hour)),
		build("web-2", "shop", "web", "succeeded", wlNow.Add(-time.Minute)),
		build("job-1", "shop", "job", "release-failed", wlNow.Add(-time.Minute)),
		build("stale-1", "shop", "stale", "failed", wlNow.Add(-48*time.Hour)),
		build("gone-1", "shop", "gone", "cancelled", wlNow.Add(-time.Minute)),
		build("blog-1", "blog", "web", "failed", wlNow.Add(-time.Minute)),
	}
	r := &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop", WindowSeconds: 600}
	f := deployFailedFinding(r, builds, nil, wlNow)
	want := []string{"shop/api", "shop/job"}
	if strings.Join(f.targets, ",") != strings.Join(want, ",") {
		t.Fatalf("targets = %v, want %v", f.targets, want)
	}
	if !strings.Contains(f.details["shop/job"], "release hook failed") {
		t.Errorf("release detail = %q", f.details["shop/job"])
	}
	// The card names the build by branch + commit, never its CR name.
	named := build("shop-api-c850e9b0ef35-mw883yzn", "shop", "api", "failed", wlNow.Add(-time.Minute))
	named.Spec.Branch, named.Spec.Ref = "main", "c850e9b0ef35aa11"
	if d := deployFailedFinding(r, []kube.KusoBuild{named}, nil, wlNow).details["shop/api"]; d != "shop/api: build of main@c850e9b failed" {
		t.Errorf("detail = %q", d)
	}
	// An already-firing target stays open past the window until a later build succeeds.
	r.FiringTargets = []string{"shop/stale"}
	f = deployFailedFinding(r, builds, nil, wlNow)
	if _, ok := f.details["shop/stale"]; !ok {
		t.Errorf("open episode for shop/stale dropped: %v", f.targets)
	}
}

func TestHealthcheckFinding(t *testing.T) {
	t.Parallel()
	row := func(svc, env string, downFor time.Duration, paused string, checkedAgo time.Duration) db.UptimeState {
		s := db.UptimeState{Namespace: "shop", Project: "shop", Service: svc, Env: env, Paused: paused, LastCheckedAt: wlNow.Add(-checkedAgo), LastStatusCode: 502}
		if downFor > 0 {
			s.DownSince = wlNow.Add(-downFor)
		}
		return s
	}
	rows := []db.UptimeState{
		row("web", "shop-web-production", 10*time.Minute, "", 30*time.Second), // fires
		row("api", "shop-api-production", 2*time.Minute, "", 30*time.Second),  // not long enough
		row("app", "shop-app-production", 0, "", 30*time.Second),              // up
		row("zzz", "shop-zzz-production", time.Hour, "sleeping", 30*time.Second),
		row("old", "shop-old-production", time.Hour, "", time.Hour), // stale row: the loop is down, not the app
	}
	r := &db.AlertRule{Kind: db.AlertKindHealthcheckFailing, Project: "shop"}
	f := healthcheckFinding(r, rows, wlNow)
	if strings.Join(f.targets, ",") != "shop/shop-web-production" {
		t.Fatalf("targets = %v", f.targets)
	}
	if !strings.Contains(f.details["shop/shop-web-production"], "HTTP 502") {
		t.Errorf("detail = %q", f.details["shop/shop-web-production"])
	}
	// While the loop is down, an open outage stays open: nobody saw it end.
	r.FiringTargets = []string{"shop/shop-old-production"}
	if f := healthcheckFinding(r, rows, wlNow); strings.Join(f.targets, ",") != "shop/shop-old-production,shop/shop-web-production" {
		t.Errorf("stale firing target: %v", f.targets)
	}
}

// The retention sweep deletes a failed build a day later; that is not a fix.
func TestDeployFailedFinding_PrunedBuildKeepsFiring(t *testing.T) {
	t.Parallel()
	r := &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop", FiringTargets: []string{"shop/api", "shop/deleted"}}
	f := deployFailedFinding(r, nil, map[string]bool{"shop/api": true}, wlNow)
	if strings.Join(f.targets, ",") != "shop/api" {
		t.Errorf("targets = %v, want [shop/api]", f.targets)
	}
}

func crObj(kind, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind, "spec": spec}}
	u.SetNamespace("kuso")
	u.SetName(name)
	return u
}

func buildObj(name, branch, phase string, completed time.Time, ann map[string]string) *unstructured.Unstructured {
	u := crObj("KusoBuild", name, map[string]any{"project": "shop", "service": "shop-api", "branch": branch})
	a := map[string]string{annBuildPhase: phase, annBuildCompletedAt: completed.Format(time.RFC3339)}
	maps.Copy(a, ann)
	u.SetAnnotations(a)
	return u
}

func TestEvalDeployFailed_EnvScope(t *testing.T) {
	t.Parallel()
	env := envObj(envFixture{ns: "kuso", project: "shop", service: "api", env: "production"})
	base := []runtime.Object{env, crObj("KusoService", "shop-api", map[string]any{"project": "shop"}),
		crObj("KusoProject", "shop", map[string]any{"defaultRepo": map[string]any{"defaultBranch": "trunk"}})}
	r := &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop", Service: "api", Env: "production"}
	feature := buildObj("f", "feature-x", "failed", wlNow.Add(-time.Minute), nil)
	fixed := buildObj("p", "feature-x", "succeeded", wlNow.Add(-time.Minute), nil)
	trunk := buildObj("m", "trunk", "failed", wlNow.Add(-2*time.Minute), nil)
	staging := buildObj("s", "trunk", "failed", wlNow.Add(-time.Minute), map[string]string{builds.AnnTargetEnv: "staging"})
	for name, tc := range map[string]struct {
		builds []runtime.Object
		want   string
	}{
		"a feature branch failed":           {[]runtime.Object{feature}, ""},
		"trunk failed, a feature built":     {[]runtime.Object{trunk, fixed}, "shop/api"},
		"a build asked for staging failed":  {[]runtime.Object{staging}, ""},
		"trunk failed before a feature did": {[]runtime.Object{trunk, feature}, "shop/api"},
	} {
		e := testEngine(fakeKube(append(slices.Clone(base), tc.builds...)...), "")
		f, err := e.evalDeployFailed(t.Context(), r, wlNow)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.targets, ","); got != tc.want {
			t.Errorf("%s: targets = %q, want %q", name, got, tc.want)
		}
	}
}

// Without an env the rule is about each service's own environment: a
// preview's build neither opens nor closes it.
func TestEvalDeployFailed_PreviewBuildsDoNotCount(t *testing.T) {
	t.Parallel()
	preview := envObj(envFixture{ns: "kuso", project: "shop", service: "api", env: "preview-pr-7"})
	base := []runtime.Object{preview, envObj(envFixture{ns: "kuso", project: "shop", service: "api", env: "production"}),
		crObj("KusoService", "shop-api", map[string]any{"project": "shop"}), crObj("KusoProject", "shop", map[string]any{})}
	forPreview := map[string]string{builds.AnnPreviewEnv: preview.GetName()}
	mainFailed := buildObj("m", "main", "failed", wlNow.Add(-2*time.Minute), nil)
	for name, tc := range map[string]struct {
		builds []runtime.Object
		want   string
	}{
		"main failed, then a preview built": {[]runtime.Object{mainFailed,
			buildObj("p", "feature-x", "succeeded", wlNow.Add(-time.Minute), forPreview)}, "shop/api"},
		"only a preview failed": {[]runtime.Object{buildObj("p", "feature-x", "failed", wlNow.Add(-time.Minute), forPreview)}, ""},
	} {
		e := testEngine(fakeKube(append(slices.Clone(base), tc.builds...)...), "")
		f, err := e.evaluateEpisodic(t.Context(), &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop"}, wlNow)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.targets, ","); got != tc.want {
			t.Errorf("%s: targets = %q, want %q", name, got, tc.want)
		}
	}
}

// A rule may store its service with the project in front ("shop-api" for
// api), and a service's own name may start with the project. The project's
// services say which one the rule means.
func TestRuleOnServiceNamedAfterItsProject(t *testing.T) {
	t.Parallel()
	svc := func(short string) []runtime.Object {
		b := crObj("KusoBuild", "b-"+short, map[string]any{"project": "shop", "service": "shop-" + short, "branch": "main"})
		b.SetAnnotations(map[string]string{annBuildPhase: "failed", annBuildCompletedAt: wlNow.Add(-time.Minute).Format(time.RFC3339)})
		return []runtime.Object{b, crObj("KusoService", "shop-"+short, map[string]any{"project": "shop"}),
			envObj(envFixture{ns: "kuso", project: "shop", service: short, env: "production"})}
	}
	proj := crObj("KusoProject", "shop", map[string]any{})
	r := &db.AlertRule{Kind: db.AlertKindDeployFailed, Project: "shop", Service: "shop-api"}
	for name, tc := range map[string]struct {
		objs []runtime.Object
		want string
	}{
		"both api and shop-api exist": {append(svc("api"), svc("shop-api")...), "shop/shop-api"},
		"only api exists":             {svc("api"), "shop/api"},
	} {
		f, err := testEngine(fakeKube(append(tc.objs, proj)...), "").evaluateEpisodic(t.Context(), r, wlNow)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(f.targets, ","); got != tc.want {
			t.Errorf("%s: targets = %q, want %q", name, got, tc.want)
		}
	}
}

func TestRolloutFailingFinding(t *testing.T) {
	t.Parallel()
	pod := func(name, hash string, age time.Duration, ready bool, restarts int32) *corev1.Pod {
		st := corev1.ConditionFalse
		if ready {
			st = corev1.ConditionTrue
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"pod-template-hash": hash}, CreationTimestamp: metav1.NewTime(wlNow.Add(-age))},
			Status: corev1.PodStatus{
				Phase:             corev1.PodRunning,
				Conditions:        []corev1.PodCondition{{Type: corev1.PodReady, Status: st}},
				ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: ready, RestartCount: restarts}},
			},
		}
	}
	hc := &kube.KusoHealthcheck{Path: "/health"}
	envs := []envTarget{
		{name: "shop-api-production", project: "shop", service: "api", env: "production", healthcheck: hc},
		{name: "shop-web-production", project: "shop", service: "web", env: "production", healthcheck: hc},
		{name: "shop-job-production", project: "shop", service: "job", env: "production", healthcheck: hc},
	}
	pods := map[string][]*corev1.Pod{
		// new pod restarted by its liveness probe, old one serving: fires
		"shop-api-production": {pod("old", "a", time.Hour, true, 0), pod("new", "b", time.Minute, false, 2)},
		// healthy rollout still starting: quiet
		"shop-web-production": {pod("old", "a", time.Hour, true, 0), pod("new", "b", 5*time.Second, false, 0)},
		// nothing old serving: that's a crashloop alert, not this one
		"shop-job-production": {pod("new", "b", time.Minute, false, 2)},
	}
	f := rolloutFailingFinding(envs, pods, nil, wlNow)
	if len(f.targets) != 1 || f.targets[0] != "shop-api-production" {
		t.Fatalf("targets = %v, want [shop-api-production]", f.targets)
	}
	if d := f.details["shop-api-production"]; !strings.Contains(d, "GET /health") || !strings.Contains(d, "previous version") {
		t.Fatalf("detail = %q", d)
	}
}
