package addons

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

const testCRDs = "/apis/application.kuso.sislelabs.com/v1alpha1/"

// mountsFixture is a project of n envs, all mounting its addon "db", over an
// apiserver.
func mountsFixture(t *testing.T, n int) (*Service, *kubetest.Server) {
	t.Helper()
	srv, cfg := kubetest.NewServer(t)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	put := func(plural, kind, name string, labels, spec map[string]any) {
		labels[kube.LabelProject] = "big"
		spec["project"] = "big"
		srv.Put(testCRDs+plural, map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind,
			"metadata": map[string]any{"name": name, "namespace": "kuso", "labels": labels}, "spec": spec,
		})
	}
	put("kusoprojects", "KusoProject", "big", map[string]any{}, map[string]any{})
	put("kusoaddons", "KusoAddon", "big-db", map[string]any{}, map[string]any{"kind": "postgres"})
	for i := range n {
		short := fmt.Sprintf("s%d", i)
		put("kusoservices", "KusoService", "big-"+short, map[string]any{kube.LabelService: short}, map[string]any{})
		put("kusoenvironments", "KusoEnvironment", "big-"+short+"-production",
			map[string]any{kube.LabelService: short, kube.LabelEnv: "production"},
			map[string]any{"service": "big-" + short, "kind": "production", "envFromSecrets": []any{"big-db-conn", "kuso-instance-shared"}})
	}
	return New(&kube.Client{Clientset: cs, Dynamic: dyn, Config: cfg}, "kuso"), srv
}

// mounting counts the envs that mount conn.
func mounting(t *testing.T, s *Service, conn string) int {
	t.Helper()
	envs, err := s.Kube.ListKusoEnvironmentsLive(context.Background(), "kuso", map[string]string{kube.LabelProject: "big"})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range envs {
		if slices.Contains(envs[i].Spec.EnvFromSecrets, conn) {
			n++
		}
	}
	return n
}

func owedMounts(t *testing.T, s *Service) *pendingMounts {
	t.Helper()
	p, err := s.Kube.GetKusoProject(context.Background(), "kuso", "big")
	if err != nil {
		t.Fatal(err)
	}
	return readPendingMounts(p)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("%s: not within 20s", what)
}

// S4-03: each env cost a list of the project's addons.
func TestAddAndDeleteListAddonsOncePerPass(t *testing.T) {
	t.Parallel()
	s, srv := mountsFixture(t, 120)
	ctx := context.Background()
	srv.Calls()
	if _, err := s.Add(ctx, "big", CreateAddonRequest{Name: "cache", Kind: "redis"}); err != nil {
		t.Fatal(err)
	}
	// What its keys collide with, before it exists and once it does; the
	// pass and its re-check.
	if n := srv.Calls()["list kusoaddons"]; n > 4 {
		t.Errorf("add lists the addons %d times, want 4", n)
	}
	if n := mounting(t, s, "big-cache-conn"); n != 120 {
		t.Errorf("%d of 120 envs mount the new addon", n)
	}
	srv.Calls()
	if err := s.Delete(ctx, "big", "cache"); err != nil {
		t.Fatal(err)
	}
	if n := srv.Calls()["list kusoaddons"]; n > 3 {
		t.Errorf("delete lists the addons %d times", n)
	}
	if n := mounting(t, s, "big-cache-conn"); n != 0 {
		t.Errorf("%d envs still mount the deleted addon", n)
	}
	if m := owedMounts(t, s); m != nil {
		t.Errorf("marker left behind: %+v", m)
	}
}

// A pass that outlasts its request goes on without it. The request ends
// once the pass has started writing envs, and the test waits for the pass
// itself: wall-clock bounds on either side failed under load (OPS-L1).
func TestAddFinishesAfterItsRequestEnded(t *testing.T) {
	t.Parallel()
	s, srv := mountsFixture(t, 60)
	settled := make(chan struct{})
	s.mountsSettled = func() { close(settled) }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan struct{})
	var writes atomic.Int32
	srv.Before(func(verb, path string) int {
		if verb == "update" && strings.Contains(path, "kusoenvironments") && writes.Add(1) == 3 {
			cancel()
			// Hold the pass until Add has returned without it.
			select {
			case <-returned:
			case <-time.After(time.Minute):
				t.Error("Add waited for the pass after its request ended")
			}
		}
		return 0
	})
	a, err := s.Add(ctx, "big", CreateAddonRequest{Name: "cache", Kind: "redis"})
	close(returned)
	if a == nil || !errors.Is(err, ErrEnvRefresh) {
		t.Fatalf("Add = %v, %v; want the addon and ErrEnvRefresh", a, err)
	}
	<-settled
	if n := mounting(t, s, "big-cache-conn"); n != 60 {
		t.Errorf("%d of 60 envs mount the addon", n)
	}
	if m := owedMounts(t, s); m != nil {
		t.Errorf("marker left behind: %+v", m)
	}
}

// What neither the request nor its server finished, the repair loop does.
func TestRepairLevelsWhatACrashLeft(t *testing.T) {
	t.Parallel()
	for _, op := range []string{"add", "delete"} {
		t.Run(op, func(t *testing.T) {
			s, srv := mountsFixture(t, 20)
			ctx := context.Background()
			run := func() error {
				_, err := s.Add(ctx, "big", CreateAddonRequest{Name: "cache", Kind: "redis"})
				return err
			}
			want := 20
			if op == "delete" {
				if err := run(); err != nil {
					t.Fatal(err)
				}
				run = func() error { return s.Delete(ctx, "big", "cache") }
				want = 0
			}
			// The apiserver stops taking env writes after the third.
			var n atomic.Int32
			srv.Before(func(verb, path string) int {
				if verb == "update" && strings.Contains(path, "kusoenvironments") && n.Add(1) > 3 {
					return 500
				}
				return 0
			})
			if err := run(); !errors.Is(err, ErrEnvRefresh) {
				t.Fatalf("err = %v, want ErrEnvRefresh", err)
			}
			if owedMounts(t, s) == nil {
				t.Fatal("nothing records that envs lag the addons")
			}
			s.repairMounts(ctx, time.Now().Add(time.Hour))
			if m := owedMounts(t, s); m == nil || m.Attempts != 1 {
				t.Fatalf("after a failed repair the marker is %+v, want one attempt", m)
			}
			srv.Before(nil)
			s.repairMounts(ctx, time.Now())
			if mounting(t, s, "big-cache-conn") == want {
				t.Error("repair ran before its next try was due")
			}
			s.repairMounts(ctx, time.Now().Add(time.Hour))
			if got := mounting(t, s, "big-cache-conn"); got != want {
				t.Errorf("%d envs mount the addon, want %d", got, want)
			}
			if m := owedMounts(t, s); m != nil {
				t.Errorf("marker left behind: %+v", m)
			}
		})
	}
}

// Nor does an environment with addons of its own go without its copy.
func TestRepairCopiesANewAddonForItsOwnEnvs(t *testing.T) {
	t.Parallel()
	s, srv := mountsFixture(t, 1)
	srv.Put(testCRDs+"kusoenvironments", map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoEnvironment",
		"metadata": map[string]any{"name": "big-s0-staging", "namespace": "kuso", "labels": map[string]any{kube.LabelProject: "big", kube.LabelService: "s0", kube.LabelEnv: "staging"},
			"annotations": map[string]any{AnnotationOwnAddons: "true"}},
		"spec": map[string]any{"project": "big", "service": "big-s0", "kind": "custom"},
	})
	ctx := context.Background()
	var copied []string
	fail := true
	s.CloneForEnv = func(_ context.Context, _, scope string, kinds []string) error {
		if fail {
			return errors.New("the apiserver is down")
		}
		copied = append(copied, scope+":"+strings.Join(kinds, ","))
		return nil
	}
	if _, err := s.Add(ctx, "big", CreateAddonRequest{Name: "cache", Kind: "redis"}); !errors.Is(err, ErrEnvRefresh) {
		t.Fatalf("err = %v, want ErrEnvRefresh", err)
	}
	fail = false
	s.repairMounts(ctx, time.Now().Add(time.Hour))
	if !slices.Equal(copied, []string{"staging:redis"}) {
		t.Errorf("copied %v", copied)
	}
	if n := mounting(t, s, "big-cache-conn"); n != 1 {
		t.Errorf("%d envs mount the new addon, want production alone", n)
	}
	if m := owedMounts(t, s); m != nil {
		t.Errorf("marker left behind: %+v", m)
	}
}

// A repair of a deleted addon's subscriptions leaves one re-added under the
// name alone.
func TestRepairKeepsSubscriptionsOfAnAddonThatExistsAgain(t *testing.T) {
	t.Parallel()
	s, _ := mountsFixture(t, 1)
	ctx := context.Background()
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "big-s0", func(svc *kube.KusoService) error {
		svc.Spec.SubscribedAddons = []string{"db", "gone"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.oweMounts(ctx, "big", "db", "gone"); err != nil {
		t.Fatal(err)
	}
	s.repairMounts(ctx, time.Now().Add(time.Hour))
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "big-s0")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(svc.Spec.SubscribedAddons, []string{"db"}) {
		t.Errorf("subscriptions = %v, want [db]", svc.Spec.SubscribedAddons)
	}
}

// Another replica's add that lands while a pass runs is seen by it, and
// mounted unless what the pass mounts has the same variables.
func TestRefreshSeesAnAddonAddedMeanwhile(t *testing.T) {
	t.Parallel()
	for kind, want := range map[string]int{"nats": 10, "redis": 0} {
		t.Run(kind, func(t *testing.T) {
			s, srv := mountsFixture(t, 10)
			var once atomic.Bool
			srv.Before(func(verb, path string) int {
				if verb == "update" && strings.Contains(path, "kusoenvironments") && once.CompareAndSwap(false, true) {
					srv.Put(testCRDs+"kusoaddons", map[string]any{
						"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": "KusoAddon",
						"metadata": map[string]any{"name": "big-other", "namespace": "kuso", "labels": map[string]any{kube.LabelProject: "big"}},
						"spec":     map[string]any{"project": "big", "kind": kind},
					})
				}
				return 0
			})
			if _, err := s.Add(context.Background(), "big", CreateAddonRequest{Name: "cache", Kind: "redis"}); err != nil {
				t.Fatal(err)
			}
			if a, b := mounting(t, s, "big-cache-conn"), mounting(t, s, "big-other-conn"); a != 10 || b != want {
				t.Errorf("cache on %d, other on %d of 10 envs, want 10 and %d", a, b, want)
			}
		})
	}
}

// A newer change of the project's addons owns the marker.
func TestClearMountsLeavesANewerMarker(t *testing.T) {
	t.Parallel()
	s, _ := mountsFixture(t, 0)
	ctx := context.Background()
	first, err := s.oweMounts(ctx, "big", "a")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.oweMounts(ctx, "big", "b")
	if err != nil {
		t.Fatal(err)
	}
	s.clearMounts(ctx, "big", first)
	got := owedMounts(t, s)
	if got == nil || got.ID != second.ID || !slices.Equal(got.Unsubscribe, []string{"b", "a"}) {
		raw, _ := json.Marshal(got)
		t.Errorf("marker = %s, want the second one, owing both", raw)
	}
	if m, err := s.oweMounts(ctx, "nosuch"); m != nil || err != nil {
		t.Errorf("project without a CR: %v, %v", m, err)
	}
}
