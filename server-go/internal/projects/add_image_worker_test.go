package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// A headless process from a registry is a worker with an image of its own:
// it starts with that image (no build, no port probes) and redeploys like
// runtime=image.
func TestAddService_ImageWorker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := defaultPodFixture(t, nil)
	created, err := s.AddService(ctx, "alpha", CreateServiceRequest{
		Name: "jobs", Runtime: "worker", Command: []string{"sleep", "infinity"},
		Image: &ServiceImageSpec{Repository: "docker.io/library/postgres", Tag: "16-alpine"},
	})
	if err != nil {
		t.Fatalf("AddService: %v", err)
	}
	if !created.Spec.RegistryImage() || created.Spec.Image == nil || created.Spec.Image.Tag != "16-alpine" {
		t.Fatalf("service image = %+v, registry image %v", created.Spec.Image, created.Spec.RegistryImage())
	}
	env, err := s.GetEnvironment(ctx, "alpha", "alpha-jobs-production")
	if err != nil {
		t.Fatalf("production env: %v", err)
	}
	if env.Spec.Runtime != "worker" || env.Spec.TCPLiveness || env.Spec.Host != "" {
		t.Errorf("env runtime=%q tcpLiveness=%v host=%q, want a worker with no probes or host", env.Spec.Runtime, env.Spec.TCPLiveness, env.Spec.Host)
	}
	if env.Spec.Image == nil || env.Spec.Image.Ref() != "docker.io/library/postgres:16-alpine" {
		t.Errorf("env image = %+v, want the worker's own image from the start", env.Spec.Image)
	}
	if env.Spec.ReplicaCount == nil || *env.Spec.ReplicaCount < 1 {
		t.Errorf("replicas = %v, want it running (nothing to build)", env.Spec.ReplicaCount)
	}

	if _, err := s.PatchService(ctx, "alpha", "jobs", PatchServiceRequest{Image: &ServiceImageSpec{Repository: "docker.io/library/postgres", Tag: "17-alpine"}}); err != nil {
		t.Fatalf("new tag: %v", err)
	}
	env, err = s.GetEnvironment(ctx, "alpha", "alpha-jobs-production")
	if err != nil {
		t.Fatal(err)
	}
	if env.Spec.Image == nil || env.Spec.Image.Tag != "17-alpine" {
		t.Errorf("after a new tag the env runs %+v", env.Spec.Image)
	}
}

func TestAddService_WorkerNeedsOneImageSource(t *testing.T) {
	t.Parallel()
	img := &ServiceImageSpec{Repository: "ghcr.io/acme/jobs"}
	for name, req := range map[string]CreateServiceRequest{
		"neither": {Name: "jobs", Runtime: "worker"},
		"both":    {Name: "jobs", Runtime: "worker", FromService: "api", Image: img},
	} {
		t.Run(name, func(t *testing.T) {
			s := defaultPodFixture(t, nil)
			if _, err := s.AddService(context.Background(), "alpha", req); !errors.Is(err, ErrInvalid) {
				t.Fatalf("err = %v, want ErrInvalid", err)
			}
		})
	}
}

// A worker added to a deployed app sat at 0 pods until the app's next build.
func TestAddFromServiceWorkerStartsOnTheSiblingsImage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name     string
		deployed bool
		hook     []string
	}{{"deployed", true, nil}, {"deployed, hook", true, []string{"migrate"}}, {"not deployed", false, nil}} {
		spec := kube.KusoEnvironmentSpec{Kind: "production"}
		if c.deployed {
			spec.Image = &kube.KusoImage{Repository: "r/alpha/web", Tag: "abc"}
		}
		s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "dockerfile"}),
			seedEnvSpec("alpha", "web", "production", "alpha-web-production", spec))
		req := CreateServiceRequest{Name: "jobs", Runtime: "worker", FromService: "web", Command: []string{"run"}}
		if c.hook != nil {
			req.Release = &PatchReleaseRequest{Command: c.hook}
		}
		if _, err := s.AddService(ctx, "alpha", req); err != nil {
			t.Fatal(err)
		}
		env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-jobs-production")
		if err != nil {
			t.Fatal(err)
		}
		tag := func(i *kube.KusoImage) string {
			if i == nil {
				return ""
			}
			return i.Tag
		}
		wantImage, wantPending, wantReplicas := "abc", "", 1
		switch {
		case !c.deployed:
			wantImage, wantReplicas = "", 0
		case c.hook != nil:
			wantImage, wantPending = "", "abc"
		}
		if a, b, n := tag(env.Spec.Image), tag(env.Spec.PendingImage), env.Spec.ReplicaCountValue(); a != wantImage || b != wantPending || n != wantReplicas {
			t.Errorf("%s: image %q pending %q replicas %d, want %q %q %d", c.name, a, b, n, wantImage, wantPending, wantReplicas)
		}
	}
}

func TestAddServiceNamesTheNameProblem(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{}))
	for name, want := range map[string]string{
		"internal-reporting-dashboard-api": "the most is 30",
		"api/web":                          `service name "api/web"`,
	} {
		_, err := s.AddService(context.Background(), "alpha", CreateServiceRequest{Name: name, Runtime: "dockerfile"})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want it to say %q", name, err, want)
		}
	}
}
