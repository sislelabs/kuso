package builds

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

func queuedIn(ns, name, project, service string, created time.Time) *kube.KusoBuild {
	return &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: ns, CreationTimestamp: metav1.NewTime(created),
			Labels: map[string]string{
				kube.LabelProject: project, kube.LabelService: service, LabelBuildState: "queued",
			},
			Annotations: map[string]string{annPhase: "queued"},
		},
		Spec: kube.KusoBuildSpec{Project: project, Service: service, Ref: "abcdef0123456789", Branch: "main"},
	}
}

// An hour-old build of a project with its own namespace is not passed by
// every newer build of one home-namespace project, and the position shown is
// the order builds really start in.
func TestDispatchIsFairAcrossNamespaces(t *testing.T) {
	t.Parallel()
	now := time.Now()
	zeta := kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "zeta", Namespace: "kuso"}, Spec: kube.KusoProjectSpec{Namespace: "kuso-zeta"}}
	seeds := []seed{
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		typedSeed(kube.GVRProjects, "KusoProject", &zeta),
	}
	for i := range 4 {
		svc := fmt.Sprintf("s%d", i)
		seeds = append(seeds, seedService("alpha", svc),
			seedBuild(queuedIn("kuso", "alpha-"+svc, "alpha", "alpha-"+svc, now.Add(time.Duration(i)*time.Second))))
	}
	s := fakeService(t, seeds...)
	s.MaxConcurrentBuilds = 1
	ctx := context.Background()
	old := seedBuild(queuedIn("kuso-zeta", "zeta-web-old", "zeta", "zeta-web", now.Add(-time.Hour)))
	if _, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace("kuso-zeta").Create(ctx, old.obj, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pos := s.QueuePositions(ctx)
	p := &Poller{Svc: s, Logger: slog.New(slog.DiscardHandler)}

	var order []string
	for range 6 {
		p.dispatchQueued(ctx, s.ScanNamespaces(ctx)...)
		var ns, name string
		for _, in := range []string{"kuso", "kuso-zeta"} {
			raw, err := s.Kube.ListKusoBuildsByLabels(ctx, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range raw {
				if b.Labels[LabelBuildState] == "" {
					ns, name = in, b.Name
				}
			}
		}
		if name == "" {
			break
		}
		order = append(order, name)
		patch := []byte(`{"metadata":{"labels":{"kuso.sislelabs.com/build-state":"done"}},"spec":{"done":true}}`)
		if _, err := s.Kube.Dynamic.Resource(kube.GVRBuilds).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		s.admitMu.Lock()
		s.admitRecent = nil
		s.admitMu.Unlock()
	}
	if len(order) != 5 || order[0] != "zeta-web-old" {
		t.Fatalf("started in order %v; the hour-old build must be first", order)
	}
	for i, name := range order {
		if pos[name] != i+1 {
			t.Errorf("%s was shown as position %d and started as number %d", name, pos[name], i+1)
		}
	}
}

// The project that got a slot longest ago is next, whatever the names say.
func TestDispatchServesTheLeastRecentProject(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ran := func(project string, ago time.Duration) seed {
		b := queuedIn("kuso", project+"-ran", project, project+"-web", now.Add(-2*time.Hour))
		b.Labels[LabelBuildState] = BuildStateDone
		b.Annotations = map[string]string{annPhase: "succeeded", annDispatchedAt: now.Add(-ago).UTC().Format(time.RFC3339)}
		return seedBuild(b)
	}
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
		seedProject("beta", "main", "https://github.com/example/beta", 0), seedService("beta", "web"),
		ran("alpha", time.Minute), ran("beta", time.Hour),
		seedBuild(queuedIn("kuso", "alpha-web-1", "alpha", "alpha-web", now.Add(-10*time.Minute))),
		seedBuild(queuedIn("kuso", "beta-web-1", "beta", "beta-web", now)),
	)
	w, err := s.waitingProjects(context.Background(), []string{"kuso"})
	if err != nil || len(w) != 2 || w[0].project != "beta" {
		t.Fatalf("%v %+v, want beta first", err, w)
	}
}

// A new build doesn't take the slot a waiting one is about to get.
func TestAdmissionLeavesFreeSlotsToTheQueue(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
		seedProject("beta", "main", "https://github.com/example/beta", 0), seedService("beta", "web"),
		seedBuild(queuedIn("kuso", "alpha-web-1", "alpha", "alpha-web", time.Now().Add(-time.Hour))),
	)
	s.MaxConcurrentBuilds = 1
	b, err := s.Create(context.Background(), "beta", "web", CreateBuildRequest{Ref: "abcdef0123456789abcdef0123456789abcdef01", TriggeredBy: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if !isQueued(b) {
		t.Error("the newcomer took the free slot ahead of an hour-old queued build")
	}
}
