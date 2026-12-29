package health

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

func addonPod(reason string) *corev1.Pod {
	p := svcPod("shop-db-0", reason)
	p.Labels = map[string]string{
		"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": "shop-db",
		kube.LabelProject: "shop", "kuso.sislelabs.com/addon": "shop-db", "kuso.sislelabs.com/addon-kind": "postgres",
	}
	return p
}

func TestAddonCrashRecovers(t *testing.T) {
	t.Parallel()
	h := newCrashHarness(t)
	h.tick(t, addonPod("CrashLoopBackOff"))
	for range healthyTicks {
		h.tick(t, addonPod(""))
	}
	if len(h.events) != 2 || h.events[1].Type != notify.EventAddonRecovered || h.events[1].Extra["addon"] != "db" {
		t.Fatalf("events = %+v, want the crash and its recovery", h.events)
	}
}

func TestCrashAlertAndRecoveryAreRetriedUntilRecorded(t *testing.T) {
	t.Parallel()
	for name, pod := range map[string]func(string) *corev1.Pod{
		"service": func(r string) *corev1.Pod { return svcPod("a", r) }, "addon": addonPod,
	} {
		t.Run(name, func(t *testing.T) {
			h, down := newCrashHarness(t), true
			h.w.emitDurable = func(e notify.Event) error {
				if down {
					return errors.New("database down")
				}
				h.events = append(h.events, e)
				return nil
			}
			h.tick(t, pod("CrashLoopBackOff"))
			down = false
			h.tick(t, pod("CrashLoopBackOff"))
			h.tick(t, pod("CrashLoopBackOff"))
			if len(h.events) != 1 {
				t.Fatalf("%d crash alerts, want 1", len(h.events))
			}
			down = true
			for range healthyTicks {
				h.tick(t, pod(""))
			}
			down = false
			for range healthyTicks {
				h.tick(t, pod(""))
			}
			if len(h.events) != 2 {
				t.Fatalf("%d events, want the crash and one recovery", len(h.events))
			}
		})
	}
}

type fakeFeed struct {
	open   []db.NotificationEvent
	closed map[int64]string
}

func (f *fakeFeed) AllOpen(context.Context) ([]db.NotificationEvent, error) { return f.open, nil }
func (f *fakeFeed) CloseRows(e notify.Event, rows []db.NotificationEvent) error {
	for _, r := range rows {
		f.closed[r.ID] = e.Title
	}
	return nil
}

func (f *fakeFeed) ids() []int64 {
	var out []int64
	for id := range f.closed {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// shopCluster: project shop with service api (production), addon db and cron
// shop-api-nightly.
func shopCluster(t *testing.T, h *crashHarness) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRAddons: "KusoAddonList", kube.GVRCrons: "KusoCronList",
	})
	put := func(gvr schema.GroupVersionResource, kind, name string, labels map[string]string, spec map[string]any) {
		u := &unstructured.Unstructured{Object: map[string]any{"spec": spec}}
		u.SetGroupVersionKind(gvr.GroupVersion().WithKind(kind))
		u.SetNamespace(testNS)
		u.SetName(name)
		u.SetLabels(labels)
		if err := dyn.Tracker().Create(gvr, u, testNS); err != nil {
			t.Fatal(err)
		}
	}
	put(kube.GVRProjects, "KusoProject", "shop", nil, map[string]any{})
	put(kube.GVRServices, "KusoService", "shop-api", nil, map[string]any{"project": "shop"})
	put(kube.GVREnvironments, "KusoEnvironment", "shop-api-production", map[string]string{kube.LabelEnv: "production"},
		map[string]any{"project": "shop", "service": "shop-api", "kind": "production"})
	put(kube.GVRAddons, "KusoAddon", "shop-db", nil, map[string]any{"project": "shop"})
	put(kube.GVRCrons, "KusoCron", "shop-api-nightly", nil, map[string]any{"project": "shop"})
	h.w.Kube.Dynamic = dyn
	return dyn
}

func openRow(id int64, typ notify.EventType, project, service string, extra map[string]string) db.NotificationEvent {
	return db.NotificationEvent{ID: id, Type: string(typ), Project: project, Service: service, Extra: extra, CreatedAt: time.Now().Add(-time.Hour)}
}

func TestEventsAboutDeletedThingsClose(t *testing.T) {
	t.Parallel()
	h := newCrashHarness(t)
	dyn := shopCluster(t, h)
	fresh := openRow(20, notify.EventBuildFailed, "shop", "api", map[string]string{"env": "preview-pr-9"})
	fresh.CreatedAt = time.Now()
	feed := &fakeFeed{closed: map[int64]string{}, open: []db.NotificationEvent{
		openRow(1, notify.EventBuildFailed, "gone", "web", nil),
		openRow(2, notify.EventBuildFailed, "shop", "old", nil),
		openRow(3, notify.EventRunFailed, "shop", "api", map[string]string{"env": "staging"}),
		openRow(4, notify.EventCronFailed, "shop", "", map[string]string{"cron": "shop-api-old"}),
		openRow(5, notify.EventBackupFailed, "shop", "", map[string]string{"addon": "cache"}),
		// Still there.
		openRow(10, notify.EventBuildFailed, "shop", "api", map[string]string{"envs": "production,staging"}),
		openRow(11, notify.EventCronFailed, "shop", "", map[string]string{"cron": "shop-api-nightly"}),
		openRow(12, notify.EventBackupFailed, "shop", "", map[string]string{"addon": "db"}),
		openRow(13, notify.EventNodeUnreachable, "", "", map[string]string{"node": "n1"}),
		// Its environment may be about to be created.
		fresh,
	}}
	h.w.Feed = feed

	failList := true
	dyn.PrependReactor("list", "kusocrons", func(k8stesting.Action) (bool, runtime.Object, error) {
		return failList, nil, errors.New("apiserver down")
	})
	h.w.closeOver(context.Background())
	if len(feed.closed) != 0 {
		t.Fatalf("closed %v without knowing what exists", feed.closed)
	}

	failList = false
	h.now = h.now.Add(closeOverEvery)
	h.w.closeOver(context.Background())
	if got := feed.ids(); !slices.Equal(got, []int64{1, 2, 3, 4, 5}) {
		t.Fatalf("closed %v, want 1 to 5", feed.closed)
	}
}

func TestCrashEventsNobodyTracksClose(t *testing.T) {
	t.Parallel()
	h := newCrashHarness(t)
	shopCluster(t, h)
	env := map[string]string{"env": "production"}
	feed := &fakeFeed{closed: map[int64]string{}, open: []db.NotificationEvent{
		openRow(1, notify.EventPodCrashed, "shop", "api", env),
		openRow(2, notify.EventAddonCrashed, "shop", "", map[string]string{"addon": "db"}),
	}}
	h.w.Feed = feed
	look := h.w.closeOver
	check := func(when string, want ...int64) {
		t.Helper()
		h.now = h.now.Add(closeOverEvery)
		look(context.Background())
		if got := feed.ids(); !slices.Equal(got, want) {
			t.Fatalf("%s: closed %v, want %v", when, feed.closed, want)
		}
	}

	h.tick(t, svcPod("a", "CrashLoopBackOff"), addonPod("CrashLoopBackOff"))
	check("crashing")
	h.tick(t, svcPod("a", ""), addonPod(""))
	check("just back up")
	h.w.crashSeen = map[string]*crashEpisode{}
	starting := svcPod("a", "")
	starting.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}
	h.tick(t, starting, addonPod(""))
	check("service not ready yet", 2)
	h.tick(t)
	look = h.w.tick
	check("service stopped", 1, 2)
	if !strings.Contains(feed.closed[1], "shop/api") {
		t.Fatalf("title %q", feed.closed[1])
	}
}

func TestPlatformEventsNobodyTracksClose(t *testing.T) {
	t.Parallel()
	h := newCrashHarness(t)
	shopCluster(t, h)
	feed := &fakeFeed{closed: map[int64]string{}, open: []db.NotificationEvent{
		openRow(1, notify.EventPlatformUnhealthy, "", "", map[string]string{"component": "operator"}),
		openRow(2, notify.EventPlatformUnhealthy, "", "", map[string]string{"component": "registry"}),
		openRow(3, notify.EventPlatformUnhealthy, "", "", map[string]string{"component": "variables"}),
	}}
	h.w.Feed = feed
	h.w.platformFine = map[string]bool{"operator": true, "registry": false}
	h.w.closeOver(context.Background())
	if got := feed.ids(); !slices.Equal(got, []int64{1}) {
		t.Fatalf("closed %v, want only the healthy component's", feed.closed)
	}
}
