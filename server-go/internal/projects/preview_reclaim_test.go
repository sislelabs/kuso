package projects

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

func seedIdlePreview(service, name, scope, lastPush string) seed {
	e := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "alpha", labelService: service, labelEnv: scope},
		},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-" + service, Kind: "preview", Branch: "agent/x"},
	}
	if lastPush != "" {
		e.Annotations = map[string]string{kube.AnnLastPushAt: lastPush}
	}
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, e)
}

func seedCloneAddon(name, scope string) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", name, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "alpha", labelEnv: scope, kube.LabelPreviewBranch: "agent-x"},
		},
		Spec: kube.KusoAddonSpec{Project: "alpha", Kind: "postgres"},
	})
}

type recordedNotices struct{ events []notify.Event }

func (r *recordedNotices) send(e notify.Event) error {
	r.events = append(r.events, e)
	return nil
}

func TestSweepIdlePreviews_WarnsThenRemovesWithData(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	// The warning is late (say the server was down): seven days are up an
	// hour after it goes out.
	pushed := now.Add(-7*24*time.Hour + time.Hour).Format(time.RFC3339)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedIdlePreview("api", "alpha-api-br-agent-x", "preview-br-agent-x", pushed),
		seedIdlePreview("web", "alpha-web-br-agent-x", "preview-br-agent-x", pushed),
		seedCloneAddon("alpha-db-br-agent-x", "preview-br-agent-x"),
	)
	rec := &recordedNotices{}
	s.Notify = rec.send
	ctx := context.Background()

	if w, r := s.SweepIdlePreviews(ctx, now, nil); w != 1 || r != 0 {
		t.Fatalf("first sweep warned/removed = %d/%d, want 1/0", w, r)
	}
	if len(rec.events) != 1 || rec.events[0].Type != notify.EventPreviewReclaimSoon {
		t.Fatalf("want one reclaim_soon notice, got %+v", rec.events)
	}
	if got := rec.events[0].Fields[0].Value; got != "`alpha-api-br-agent-x`, `alpha-web-br-agent-x`" {
		t.Errorf("notice lists %s", got)
	}
	if w, r := s.SweepIdlePreviews(ctx, now.Add(5*time.Minute), nil); w != 0 || r != 0 {
		t.Fatalf("repeat sweep warned/removed = %d/%d, want nothing", w, r)
	}
	// The removal still waits out the full day of notice.
	if _, r := s.SweepIdlePreviews(ctx, now.Add(2*time.Hour), nil); r != 0 {
		t.Fatal("removed before a full day of notice")
	}
	if _, r := s.SweepIdlePreviews(ctx, now.Add(reclaimNotice), nil); r != 1 {
		t.Fatal("idle preview not removed after the notice")
	}
	for _, n := range []string{"alpha-api-br-agent-x", "alpha-web-br-agent-x"} {
		if getEnv(t, s, n) != nil {
			t.Errorf("%s still present", n)
		}
	}
	if a, err := s.Kube.GetKusoAddon(ctx, "kuso", "alpha-db-br-agent-x"); err == nil && a != nil {
		t.Error("the branch env's database clone survived the reclaim")
	}
	if last := rec.events[len(rec.events)-1]; last.Type != notify.EventPreviewReclaimed || last.Severity != "warn" {
		t.Errorf("reclaim not announced as needing attention: %+v", last)
	}
}

func TestSweepIdlePreviews_PushAfterWarningKeepsIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedIdlePreview("api", "alpha-api-pr-4", "preview-pr-4", now.Add(-6*24*time.Hour-time.Hour).Format(time.RFC3339)),
	)
	s.Notify = (&recordedNotices{}).send
	ctx := context.Background()
	if w, _ := s.SweepIdlePreviews(ctx, now, nil); w != 1 {
		t.Fatal("not warned")
	}
	// A push: the dispatcher restamps last-push and drops the warning.
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-api-pr-4", func(e *kube.KusoEnvironment) error {
		e.Annotations[kube.AnnLastPushAt] = now.Add(time.Hour).Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, r := s.SweepIdlePreviews(ctx, now.Add(2*reclaimNotice), nil); r != 0 || getEnv(t, s, "alpha-api-pr-4") == nil {
		t.Fatal("a preview pushed to after its warning was removed")
	}
}

// Previews from before the upgrade carry no last-push stamp: their clock
// starts at the first sweep, so nothing goes right after an upgrade.
func TestSweepIdlePreviews_UnstampedStartsClockNow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}), seedIdlePreview("api", "alpha-api-pr-4", "preview-pr-4", ""))
	rec := &recordedNotices{}
	s.Notify = rec.send
	ctx := context.Background()
	if w, r := s.SweepIdlePreviews(ctx, now, nil); w+r != 0 || len(rec.events) != 0 {
		t.Fatalf("an unstamped preview was acted on at once: %d/%d %+v", w, r, rec.events)
	}
	if got := getEnv(t, s, "alpha-api-pr-4").Annotations[kube.AnnLastPushAt]; got != now.Format(time.RFC3339) {
		t.Errorf("last push stamped %q, want now", got)
	}
	if w, _ := s.SweepIdlePreviews(ctx, now.Add(6*24*time.Hour+time.Minute), nil); w != 1 {
		t.Error("not warned six days after the clock started")
	}
}

func TestSweepIdlePreviews_OffAndFailedNotice(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	old := now.Add(-30 * 24 * time.Hour).Format(time.RFC3339)
	zero := 0
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{Previews: &kube.KusoPreviewsSpec{ReclaimAfterDays: &zero}}),
		seedIdlePreview("api", "alpha-api-pr-4", "preview-pr-4", old),
	)
	if w, r := s.SweepIdlePreviews(context.Background(), now, nil); w+r != 0 {
		t.Fatal("reclaim ran with reclaimAfterDays 0")
	}

	s2 := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}), seedIdlePreview("api", "alpha-api-pr-4", "preview-pr-4", old))
	s2.Notify = func(notify.Event) error { return errors.New("outbox down") }
	var errs []string
	for i := range 3 {
		s2.SweepIdlePreviews(context.Background(), now.Add(time.Duration(i)*48*time.Hour), func(name string, _ error) { errs = append(errs, name) })
	}
	if getEnv(t, s2, "alpha-api-pr-4") == nil {
		t.Fatal("removed although the warning never went out")
	}
	if !slices.Contains(errs, "preview-pr-4") {
		t.Errorf("failed warning not reported: %v", errs)
	}
}

// A branch env named like a PR preview ("agent/pr-12") must expire by its
// TTL, not live as long as PR #12 stays open.
func TestSweepExpiredPreviews_BranchEnvIgnoresPRState(t *testing.T) {
	t.Parallel()
	env := seedIdlePreview("api", "alpha-api-br-agent-pr-12", "preview-br-agent-pr-12", "")
	env.obj.Object["spec"].(map[string]any)["ttl"] = map[string]any{"expiresAt": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)}
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}), env)
	s.PreviewPROpen = func(context.Context, string, int) (bool, error) { return true, nil }
	if n, err := s.SweepExpiredPreviews(context.Background(), nil); err != nil || n != 1 {
		t.Fatalf("deleted %d (err %v), want the expired branch env", n, err)
	}
}

func TestValidateBranchEnvs(t *testing.T) {
	t.Parallel()
	for _, bad := range []BranchEnvsRequest{
		{Pattern: "agent/* x"},
		{Pattern: "agent/*", TTL: "30m"},
		{Pattern: "agent/*", TTL: "3d"},
		{Pattern: "agent/*", Max: 101},
	} {
		if _, err := validateBranchEnvs(&bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v, want ErrInvalid", bad, err)
		}
	}
	if got, err := validateBranchEnvs(&BranchEnvsRequest{Pattern: " "}); got != nil || err != nil {
		t.Errorf("blank pattern = %+v, %v; want off", got, err)
	}
	got, err := validateBranchEnvs(&BranchEnvsRequest{Pattern: "agent/*", TTL: "72h", Max: 3})
	if err != nil || got.Pattern != "agent/*" || got.TTL != "72h" || got.Max != 3 {
		t.Errorf("valid = %+v, %v", got, err)
	}
}

func TestListPreviews_GroupsBranchEnvAcrossServices(t *testing.T) {
	t.Parallel()
	pushed := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedIdlePreview("web", "alpha-web-br-agent-x", "preview-br-agent-x", pushed.Format(time.RFC3339)),
		seedIdlePreview("api", "alpha-api-br-agent-x", "preview-br-agent-x", pushed.Format(time.RFC3339)),
	)
	got, err := s.ListPreviews(context.Background(), "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("want one preview, got %+v", got)
	}
	p := got[0]
	if p.Name != "preview-br-agent-x" || p.Kind != "branch" || p.Branch != "agent/x" {
		t.Errorf("preview = %+v", p)
	}
	if len(p.Services) != 2 || p.Services[0].Service != "api" || p.Services[1].Service != "web" {
		t.Errorf("services = %+v", p.Services)
	}
	if want := pushed.Add(7 * 24 * time.Hour).Format(time.RFC3339); p.ReclaimAt != want {
		t.Errorf("reclaimAt = %q, want %q", p.ReclaimAt, want)
	}
}

// C9-2: a push landing between the sweep's list and its delete keeps the
// preview; the delete carries the listed resourceVersion.
func TestSweepIdlePreviews_PushDuringSweepKeepsIt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedIdlePreview("api", "alpha-api-pr-4", "preview-pr-4", now.Add(-7*24*time.Hour+time.Hour).Format(time.RFC3339)),
	)
	s.Notify = (&recordedNotices{}).send
	ctx := context.Background()
	if w, _ := s.SweepIdlePreviews(ctx, now, nil); w != 1 {
		t.Fatal("not warned")
	}
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	// The fake tracker keeps no resourceVersions; give the env one.
	listed, err := dyn.Tracker().Get(kube.GVREnvironments, "kuso", "alpha-api-pr-4")
	if err != nil {
		t.Fatal(err)
	}
	listed.(*unstructured.Unstructured).SetResourceVersion("1")
	if err := dyn.Tracker().Update(kube.GVREnvironments, listed, "kuso"); err != nil {
		t.Fatal(err)
	}
	dyn.PrependReactor("delete", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		cur, err := dyn.Tracker().Get(kube.GVREnvironments, "kuso", "alpha-api-pr-4")
		if err != nil {
			return false, nil, nil
		}
		u := cur.(*unstructured.Unstructured)
		if u.GetResourceVersion() == "1" {
			u.SetResourceVersion("2")
			u.SetAnnotations(map[string]string{kube.AnnLastPushAt: now.Add(reclaimNotice).Format(time.RFC3339)})
			if err := dyn.Tracker().Update(kube.GVREnvironments, u, "kuso"); err != nil {
				t.Error(err)
			}
		}
		p := a.(k8stesting.DeleteAction).GetDeleteOptions().Preconditions
		if p != nil && p.ResourceVersion != nil && *p.ResourceVersion != u.GetResourceVersion() {
			return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "kusoenvironments"}, "alpha-api-pr-4", errors.New("rv changed"))
		}
		return false, nil, nil
	})
	var errs []string
	if _, r := s.SweepIdlePreviews(ctx, now.Add(reclaimNotice), func(n string, err error) { errs = append(errs, n+": "+err.Error()) }); r != 0 {
		t.Fatal("removed a preview pushed to during the sweep")
	}
	if getEnv(t, s, "alpha-api-pr-4") == nil {
		t.Fatal("preview gone")
	}
	if len(errs) != 0 {
		t.Errorf("a changed preview was reported as a failure: %v", errs)
	}
}
