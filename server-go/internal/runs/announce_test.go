package runs

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

type flakyEmitter struct {
	recordingEmitter
	down bool
}

func (f *flakyEmitter) Emit(e RunEvent) error {
	if f.down {
		return errors.New("database down")
	}
	return f.recordingEmitter.Emit(e)
}

func finishedRunPoller(t *testing.T, n EventEmitter, change ...func(*kube.KusoRun)) *Poller {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns: "KusoRunList", kube.GVRProjects: "KusoProjectList",
	})
	r := &kube.KusoRun{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-run", UID: "u1", Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour))},
		Spec:       kube.KusoRunSpec{Project: "alpha", Service: "alpha-web", TimeoutSeconds: 600},
	}
	for _, c := range change {
		c(r)
	}
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(r)
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
	if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	p := &Poller{Svc: &Service{Kube: &kube.Client{Dynamic: dyn}, Notifier: n, Namespace: "kuso"}, Logger: slog.Default()}
	p.failIfJobLost(context.Background(), "kuso", r, time.Now())
	return p
}

// A run ends once. When its event can't be recorded then, it goes out later,
// also from the replica that takes over, and only once.
func TestRunOutcomeIsAnnouncedOnceTheDatabaseIsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tick := func(p *Poller) {
		t.Helper()
		if err := p.tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	n := &flakyEmitter{down: true}
	first := finishedRunPoller(t, n)
	tick(first)
	if len(n.events) != 0 {
		t.Fatalf("events while the database is down: %+v", n.events)
	}

	n.down = false
	next := &Poller{Svc: first.Svc, Logger: slog.Default()}
	for range 3 {
		tick(next)
	}
	tick(&Poller{Svc: first.Svc, Logger: slog.Default()})
	if len(n.events) != 1 || n.events[0].Kind != "failed" || n.events[0].RunName != "alpha-web-run" {
		t.Fatalf("events = %+v, want the failure once", n.events)
	}
}

func TestAnnouncedRunIsNotAnnouncedAgain(t *testing.T) {
	t.Parallel()
	n := &flakyEmitter{}
	p := finishedRunPoller(t, n)
	p.announceOwed(context.Background(), []string{"kuso"})
	if len(n.events) != 1 {
		t.Fatalf("events = %+v, want one", n.events)
	}
}

func TestAnnouncedRunWhoseMarkStaysIsNotAnnouncedAgain(t *testing.T) {
	t.Parallel()
	n := &flakyEmitter{down: true}
	p := finishedRunPoller(t, n)
	n.down = false
	stuck := true
	p.Svc.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "kusoruns", func(k8stesting.Action) (bool, runtime.Object, error) {
		return stuck, nil, errors.New("apiserver timeout")
	})
	for range 3 {
		p.announceOwed(context.Background(), []string{"kuso"})
	}
	stuck = false
	p.announceOwed(context.Background(), []string{"kuso"})
	if len(n.events) != 1 {
		t.Fatalf("events = %+v, want one", n.events)
	}
}

func TestSandboxOutcomeIsNotAnnounced(t *testing.T) {
	t.Parallel()
	n := &flakyEmitter{}
	p := finishedRunPoller(t, n, func(r *kube.KusoRun) { r.Spec.Mode = kube.RunModeSandbox })
	p.announceOwed(context.Background(), []string{"kuso"})
	if len(n.events) != 0 {
		t.Fatalf("events = %+v, want none", n.events)
	}
}

func TestOldRunOutcomeIsNoNews(t *testing.T) {
	t.Parallel()
	n := &flakyEmitter{down: true}
	p := finishedRunPoller(t, n)
	n.down = false
	if err := p.patch(context.Background(), "kuso", "alpha-web-run", `{"metadata":{"annotations":{"`+annRunCompletedAt+`":"`+time.Now().Add(-48*time.Hour).UTC().Format(time.RFC3339)+`"}}}`); err != nil {
		t.Fatal(err)
	}
	p.announceOwed(context.Background(), []string{"kuso"})
	if len(n.events) != 0 {
		t.Fatalf("events = %+v, want none", n.events)
	}
}
