package projects

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/imagecheck"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

// replicas returns n services over one strict cluster: their in-process
// locks don't see each other.
func replicas(t *testing.T, n int, mutProd, mutStaging func(*kube.KusoEnvironment)) []*Service {
	t.Helper()
	first := imageDeployService(t, mutProd, mutStaging)
	dyn := first.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
	kubetest.Strict(dyn)
	ctx := context.Background()
	for _, gvr := range []string{"alpha-web-production", "alpha-web-staging"} {
		u, err := dyn.Resource(kube.GVREnvironments).Namespace("kuso").Get(ctx, gvr, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dyn.Resource(kube.GVREnvironments).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	u, err := dyn.Resource(kube.GVRServices).Namespace("kuso").Get(ctx, "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(kube.GVRServices).Namespace("kuso").Update(ctx, u, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	out := []*Service{first}
	for len(out) < n {
		out = append(out, New(&kube.Client{Dynamic: dyn, Clientset: first.Kube.Clientset}, "kuso"))
	}
	return out
}

type resolverFunc func()

func (f resolverFunc) Resolve(context.Context, string, string, []byte) imagecheck.Result {
	f()
	return imagecheck.Result{Status: imagecheck.Unknown}
}

func effectiveTag(e kube.KusoEnvironment) string {
	if e.Spec.PendingImage != nil {
		return e.Spec.PendingImage.Tag
	}
	return e.Spec.Image.Tag
}

// C-2 (b): whatever two production deploys do to each other, the service
// ends up naming the image production has.
func TestDeployEnvImage_OverlappingProductionDeploys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for round := range 25 {
		rs := replicas(t, 3, nil, nil)
		var wg sync.WaitGroup
		for i := range 6 {
			tag := fmt.Sprintf("v%d", 1+rand.Intn(3)) // v1 is what it runs
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := rs[i%3].DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: tag, AllowExec: true}); err != nil {
					t.Errorf("deploy %s: %v", tag, err)
				}
			}()
		}
		wg.Wait()
		svc, err := rs[0].GetService(ctx, "alpha", "web")
		if err != nil {
			t.Fatal(err)
		}
		prod := envByName(t, rs[0], "alpha", "web")["alpha-web-production"]
		if svc.Spec.Image.Tag != prod.Spec.Image.Tag {
			t.Fatalf("round %d: service %s, production %s", round, svc.Spec.Image.Tag, prod.Spec.Image.Tag)
		}
	}
}

// The deploy whose env write came first reads the env, then the other one
// deploys what the service names already and so writes no service: nothing
// tells the first that what it read is old.
func TestDeployEnvImage_BackToTheServicesImageMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := replicas(t, 2, nil, nil)
	once(rs[0], "update", "kusoservices", "alpha-web", func() {
		if _, err := rs[1].DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "v1", AllowExec: true}); err != nil {
			t.Error(err)
		}
	})
	if _, err := rs[0].DeployEnvImage(ctx, "alpha", "web", "production", DeployImageRequest{Tag: "v2", AllowExec: true}); err != nil {
		t.Fatal(err)
	}
	svc, err := rs[0].GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	if prod := envByName(t, rs[0], "alpha", "web")["alpha-web-production"]; svc.Spec.Image.Tag != prod.Spec.Image.Tag {
		t.Errorf("service %s, production %s", svc.Spec.Image.Tag, prod.Spec.Image.Tag)
	}
}

// The same for a save that is undone while it is on its way to an env.
func TestPropagate_UndoneMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := replicas(t, 2, func(e *kube.KusoEnvironment) { e.Spec.SetReplicaCount(1) }, nil)
	scale := func(s *Service, n int) {
		if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &n}}); err != nil {
			t.Error(err)
		}
	}
	scale(rs[0], 1)
	once(rs[0], "update", "kusoenvironments", "alpha-web-production", func() { scale(rs[1], 1) })
	scale(rs[0], 3)
	svc, err := rs[0].GetService(ctx, "alpha", "web")
	if err != nil {
		t.Fatal(err)
	}
	prod := envByName(t, rs[0], "alpha", "web")["alpha-web-production"]
	if got, want := *prod.Spec.ReplicaCount, effectiveScaleMin(svc); got != want {
		t.Errorf("production runs %d, its service says %d", got, want)
	}
}

// The repair loop acts for nobody, so it must not write what the caller of the
// save was refused. The other envs still get theirs.
func TestPropagate_RefusedEnvIsNotOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := replicas(t, 2, func(e *kube.KusoEnvironment) { e.Spec.SetReplicaCount(1) }, func(e *kube.KusoEnvironment) { e.Spec.SetReplicaCount(1) })
	staging := true
	rs[0].Kube.Dynamic = kubetest.Hook(rs[0].Kube.Dynamic, func(verb, resource, name string) error {
		switch {
		case verb != "update" || resource != "kusoenvironments":
		case name == "alpha-web-production":
			return fmt.Errorf("no: %w", kube.ErrWriteRefused)
		case staging:
			return errors.New("the apiserver is down")
		}
		return nil
	})
	three := 3
	_, _ = rs[0].PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &three}})
	staging = false
	for i := range 3 {
		rs[1].repairPropagation(ctx, time.Now().Add(time.Duration(i+1)*time.Hour))
	}
	envs := envByName(t, rs[0], "alpha", "web")
	if n := *envs["alpha-web-production"].Spec.ReplicaCount; n != 1 {
		t.Errorf("the refused env was written: %d replicas", n)
	}
	if n := *envs["alpha-web-staging"].Spec.ReplicaCount; n != 3 {
		t.Errorf("staging runs %d, want 3", n)
	}
}

// C-2 (a): the service's image changes on another replica while an env goes
// back to following it. The env must not stay on the old image.
func TestFollowServiceImage_ServiceMovesMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, at := range []string{"before", "after"} {
		rs := replicas(t, 2, nil, func(e *kube.KusoEnvironment) {
			e.Spec.Image.Tag = "own"
			e.Annotations[kube.AnnOwnImage] = "true"
		})
		move := func() {
			if _, err := rs[1].PatchService(ctx, "alpha", "web", PatchServiceRequest{Image: &ServiceImageSpec{Repository: "ghcr.io/acme/web", Tag: "v2"}}); err != nil {
				t.Errorf("patch: %v", err)
			}
		}
		if at == "before" {
			once(rs[0], "update", "kusoenvironments", "alpha-web-staging", move)
		} else {
			moved := false
			rs[0].Images = resolverFunc(func() {
				if !moved {
					moved = true
					move()
				}
			})
		}
		if _, err := rs[0].FollowServiceImage(ctx, "alpha", "web", "staging"); err != nil {
			t.Fatalf("%s: %v", at, err)
		}
		svc, _ := rs[0].GetService(ctx, "alpha", "web")
		st := envByName(t, rs[0], "alpha", "web")["alpha-web-staging"]
		if svc.Spec.Image.Tag != "v2" || effectiveTag(st) != "v2" || st.Annotations[kube.AnnOwnImage] != "" {
			t.Errorf("%s: service %s staging %s own=%q", at, svc.Spec.Image.Tag, effectiveTag(st), st.Annotations[kube.AnnOwnImage])
		}
	}
}

// C-2 (c): a release hook added while the image was being looked up still
// runs first.
func TestDeployEnvImage_HookAddedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := replicas(t, 2, nil, nil)
	once(rs[0], "update", "kusoenvironments", "alpha-web-staging", func() {
		if _, err := rs[1].Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
			e.Spec.Release = &kube.KusoReleaseSpec{Command: []string{"migrate"}}
			return nil
		}); err != nil {
			t.Error(err)
		}
	})
	out, err := rs[0].DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"})
	if err != nil || !out.Pending {
		t.Fatalf("%+v %v", out, err)
	}
	st := envByName(t, rs[0], "alpha", "web")["alpha-web-staging"]
	if st.Spec.Image.Tag != "v1" || st.Spec.PendingImage == nil || st.Spec.PendingImage.Tag != "v2" {
		t.Errorf("image %+v pending %+v", st.Spec.Image, st.Spec.PendingImage)
	}
}

// Who may not change the repository may not change it back either.
func TestDeployEnvImage_RepositoryChangedMeanwhile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rs := replicas(t, 2, nil, nil)
	once(rs[0], "update", "kusoenvironments", "alpha-web-staging", func() {
		if _, err := rs[1].DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Repository: "ghcr.io/acme/new", Tag: "n1", AllowExec: true}); err != nil {
			t.Error(err)
		}
	})
	if _, err := rs[0].DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
	if st := envByName(t, rs[0], "alpha", "web")["alpha-web-staging"]; st.Spec.Image.Repository != "ghcr.io/acme/new" {
		t.Errorf("image %+v", st.Spec.Image)
	}
}

// Deploying what already runs takes back an image that waits for its hook,
// and nothing built before may take its place.
func TestDeployEnvImage_UnchangedTakesBackPending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := imageDeployService(t, nil, func(e *kube.KusoEnvironment) {
		e.Spec.Release = &kube.KusoReleaseSpec{Command: []string{"migrate"}}
	})
	if _, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v2"}); err != nil {
		t.Fatal(err)
	}
	env := envByName(t, s, "alpha", "web")["alpha-web-staging"]
	pendingAt := kube.LastDeployAt(&env)
	out, err := s.DeployEnvImage(ctx, "alpha", "web", "staging", DeployImageRequest{Tag: "v1"})
	if err != nil || !out.Unchanged {
		t.Fatalf("%+v %v", out, err)
	}
	env = envByName(t, s, "alpha", "web")["alpha-web-staging"]
	if env.Spec.PendingImage != nil || kube.LastDeployAt(&env) <= pendingAt {
		t.Errorf("pending %+v, last deploy %s (was %s)", env.Spec.PendingImage, kube.LastDeployAt(&env), pendingAt)
	}
}
