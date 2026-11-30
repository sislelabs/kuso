package builds

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func mergeInto(dst, patch map[string]any) {
	for k, v := range patch {
		if v == nil {
			delete(dst, k)
			continue
		}
		if pm, ok := v.(map[string]any); ok {
			dm, _ := dst[k].(map[string]any)
			if dm == nil {
				dm = map[string]any{}
				dst[k] = dm
			}
			mergeInto(dm, pm)
			continue
		}
		dst[k] = v
	}
}

// enforceBuildVersions makes the fake apiserver bump resourceVersion on
// every build patch and reject a stale precondition, which it ignores by
// default.
func enforceBuildVersions(dyn *dynamicfake.FakeDynamicClient, tracker k8stesting.ObjectTracker) {
	dyn.PrependReactor("patch", "kusobuilds", func(a k8stesting.Action) (bool, runtime.Object, error) {
		pa := a.(k8stesting.PatchAction)
		obj, err := tracker.Get(kube.GVRBuilds, pa.GetNamespace(), pa.GetName())
		if err != nil {
			return true, nil, err
		}
		u := obj.(*unstructured.Unstructured).DeepCopy()
		var patch map[string]any
		if err := json.Unmarshal(pa.GetPatch(), &patch); err != nil {
			return true, nil, err
		}
		if meta, _ := patch["metadata"].(map[string]any); meta != nil {
			if want, ok := meta["resourceVersion"].(string); ok && want != u.GetResourceVersion() {
				return true, nil, apierrors.NewConflict(kube.GVRBuilds.GroupResource(), pa.GetName(), errors.New("stale"))
			}
		}
		rv, _ := strconv.Atoi(u.GetResourceVersion())
		mergeInto(u.Object, patch)
		u.SetResourceVersion(strconv.Itoa(rv + 1))
		return true, u, tracker.Update(kube.GVRBuilds, u, pa.GetNamespace())
	})
}

// raceServices enforces build versions on s and returns a second service
// on the same objects,
// for use inside the first one's reactors (a fake client holds its lock
// while they run).
func raceServices(s *Service) *Service {
	dyn := s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	other := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme())
	other.PrependReactor("*", "*", k8stesting.ObjectReaction(dyn.Tracker()))
	enforceBuildVersions(dyn, dyn.Tracker())
	enforceBuildVersions(other, dyn.Tracker())
	return &Service{Kube: &kube.Client{Clientset: s.Kube.Clientset, Dynamic: other}, Namespace: s.Namespace}
}

func raceBuild(labels map[string]string) *kube.KusoBuild {
	return &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-q", Namespace: "kuso", ResourceVersion: "1", Labels: labels, Annotations: map[string]string{}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: "abc", Branch: "main",
			Repo:  &kube.KusoRepoRef{URL: "https://github.com/example/alpha"},
			Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "abc"}},
	}
}

// onRead runs fn once, after the nth read of a resource and before the
// caller acts on it.
func onRead(s *Service, verb, resource string, nth int, fn func()) {
	n := 0
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor(verb, resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		n++
		if n == nth {
			fn()
		}
		return false, nil, nil
	})
}

// CON-06: a cancel landing between promoteOne's re-read and its patch must
// not be undone into a pending build with spec.done set.
func TestPromoteOne_CancelDuringDispatchWins(t *testing.T) {
	t.Parallel()
	b := raceBuild(map[string]string{LabelBuildState: "queued", kube.LabelProject: "alpha", kube.LabelService: "alpha-web"})
	b.Annotations[annPhase] = "queued"
	b.Spec.Image = nil
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"), seedBuild(b))
	other := raceServices(s)
	ctx := context.Background()
	// promoteOne reads the service after its own re-read of the build.
	onRead(s, "get", "kusoservices", 1, func() {
		if err := other.Cancel(ctx, "alpha", "web", b.Name); err != nil {
			t.Errorf("cancel: %v", err)
		}
	})
	p := &Poller{Svc: s}
	if p.promoteOne(ctx, "kuso", "alpha", "alpha-web", b) {
		t.Error("promoteOne dispatched a cancelled build")
	}
	cur, err := s.Kube.GetKusoBuild(ctx, "kuso", b.Name)
	if err != nil {
		t.Fatal(err)
	}
	if buildPhase(cur) != "cancelled" || cur.Labels[LabelBuildState] != "done" {
		t.Errorf("phase=%q state=%q, want cancelled/done", buildPhase(cur), cur.Labels[LabelBuildState])
	}
}

// CON-07: a cancel that succeeds keeps the image from going live, and one
// that comes too late is refused instead of reporting success.
func TestMarkSucceeded_CancelRacesPromote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verb, resource string
		nth                  int
		wantCancel           error
		wantPhase            string
		wantLive             bool
	}{
		// markSucceeded has re-read the build; promoteImageCount is
		// listing the envs.
		{"before the image goes live", "list", "kusoenvironments", 1, nil, "cancelled", false},
		// promoteEnvImageCAS has read the env it is about to update.
		{"while the image goes live", "get", "kusoenvironments", 1, ErrConflict, "succeeded", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := raceBuild(map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web"})
			s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
				seedProductionEnv("alpha", "web"), seedBuild(b))
			other := raceServices(s)
			ctx := context.Background()
			fired := false
			onRead(s, tc.verb, tc.resource, tc.nth, func() {
				fired = true
				if err := other.Cancel(ctx, "alpha", "web", b.Name); !errors.Is(err, tc.wantCancel) {
					t.Errorf("cancel = %v, want %v", err, tc.wantCancel)
				}
			})
			p := &Poller{Svc: s, Interval: time.Hour}
			if err := p.markSucceeded(ctx, "kuso", b); err != nil {
				t.Fatalf("markSucceeded: %v", err)
			}
			if !fired {
				t.Fatal("the cancel never ran")
			}
			cur, err := s.Kube.GetKusoBuild(ctx, "kuso", b.Name)
			if err != nil {
				t.Fatal(err)
			}
			if buildPhase(cur) != tc.wantPhase {
				t.Errorf("phase = %q, want %q", buildPhase(cur), tc.wantPhase)
			}
			env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
			if err != nil {
				t.Fatal(err)
			}
			if live := env.Spec.Image != nil && env.Spec.Image.Tag == "abc"; live != tc.wantLive {
				t.Errorf("image live = %v, want %v", live, tc.wantLive)
			}
		})
	}
}

// A promotion that reached no env leaves the build cancellable.
func TestPromote_FailureReleasesTheClaim(t *testing.T) {
	t.Parallel()
	b := raceBuild(map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web"})
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"),
		seedProductionEnv("alpha", "web"), seedBuild(b))
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", "kusoenvironments",
		func(k8stesting.Action) (bool, runtime.Object, error) { return true, nil, errors.New("etcd down") })
	raceServices(s)
	ctx := context.Background()
	if _, err := (&Poller{Svc: s}).promoteImageCount(ctx, "kuso", b); err == nil {
		t.Fatal("promote should fail")
	}
	if err := s.Cancel(ctx, "alpha", "web", b.Name); err != nil {
		t.Errorf("cancel after a failed promote: %v", err)
	}
}
