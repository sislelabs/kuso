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

func finishedRunPoller(t *testing.T, n EventEmitter) *Poller {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns: "KusoRunList", kube.GVRProjects: "KusoProjectList",
	})
	r := &kube.KusoRun{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-run", UID: "u1", Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now().Add(-2 * time.Hour))},
		Spec:       kube.KusoRunSpec{Project: "alpha", Service: "alpha-web", TimeoutSeconds: 600},
	}
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(r)
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
	if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	p := &Poller{Svc: &Service{Kube: &kube.Client{Dynamic: dyn}, Notifier: n}, Logger: slog.Default()}
	p.failIfJobLost(context.Background(), "kuso", r, time.Now())
	return p
}

// A run ends once. When its event can't be recorded then, it goes out later,
// also from the replica that takes over, and only once.
func TestRunOutcomeIsAnnouncedOnceTheDatabaseIsBack(t *testing.T) {
	ctx, ns := context.Background(), []string{"kuso"}
	n := &flakyEmitter{down: true}
	first := finishedRunPoller(t, n)
	first.announceOwed(ctx, ns)
	if len(n.events) != 0 {
		t.Fatalf("events while the database is down: %+v", n.events)
	}

	n.down = false
	next := &Poller{Svc: first.Svc, Logger: slog.Default()}
	for range 3 {
		next.announceOwed(ctx, ns)
	}
	(&Poller{Svc: first.Svc, Logger: slog.Default()}).announceOwed(ctx, ns)
	if len(n.events) != 1 || n.events[0].Kind != "failed" || n.events[0].RunName != "alpha-web-run" {
		t.Fatalf("events = %+v, want the failure once", n.events)
	}
}

func TestAnnouncedRunIsNotAnnouncedAgain(t *testing.T) {
	n := &flakyEmitter{}
	p := finishedRunPoller(t, n)
	p.announceOwed(context.Background(), []string{"kuso"})
	if len(n.events) != 1 {
		t.Fatalf("events = %+v, want one", n.events)
	}
}
