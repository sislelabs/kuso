package projects

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
)

func TestWakeServiceEnv_WakesRequestedEnvAndStampsActivity(t *testing.T) {
	t.Parallel()
	zero := int32(0)
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnv("alpha", "web", "staging", "dev", "alpha-web-staging"),
	)
	s.Kube.Clientset = k8sfake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso"},
		Spec:       appsv1.DeploymentSpec{Replicas: &zero},
	})
	ctx := context.Background()
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
		e.Annotations = map[string]string{scaledown.PreSleepReplicasAnnotation: "2"}
		e.Spec.SetReplicaCount(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := s.WakeServiceEnv(ctx, "alpha", "web", "staging"); err != nil {
		t.Fatalf("WakeServiceEnv: %v", err)
	}
	env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
	if got := env.Spec.ReplicaCountValue(); got != 2 {
		t.Fatalf("staging replicaCount = %d, want pre-sleep 2", got)
	}
	if env.Annotations[scaledown.LastActivityAnnotation] == "" {
		t.Fatal("last-activity not stamped; scaledown would re-sleep on the next tick")
	}
	dep, _ := s.Kube.Clientset.AppsV1().Deployments("kuso").Get(ctx, "alpha-web-staging", metav1.GetOptions{})
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 2 {
		t.Fatalf("deployment replicas = %v, want 2 (HPA envs only wake via the Deployment)", dep.Spec.Replicas)
	}
}

func TestWakeServiceEnv_RefusesStoppedService(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Stopped: true}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	s.Kube.Clientset = k8sfake.NewSimpleClientset()
	if err := s.WakeService(context.Background(), "alpha", "web"); !errors.Is(err, ErrConflict) {
		t.Fatalf("err = %v, want ErrConflict", err)
	}
}

func TestWakeServiceEnv_UnknownEnv(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
	)
	s.Kube.Clientset = k8sfake.NewSimpleClientset()
	if err := s.WakeServiceEnv(context.Background(), "alpha", "web", "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

// Changing the scale of a sleeping env used to record it as awake while its
// Deployment stayed at 0.
func TestPatchService_ScaleKeepsASleepingEnvAsleep(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha"}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	ctx := context.Background()
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
		e.Annotations = map[string]string{scaledown.PreSleepReplicasAnnotation: "1"}
		e.Spec.SetReplicaCount(0)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	minPods, cpu := 2, 90
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Scale: &PatchScaleRequest{Min: &minPods, TargetCPU: &cpu}}); err != nil {
		t.Fatal(err)
	}
	env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	if err != nil {
		t.Fatal(err)
	}
	if env.Spec.ReplicaCountValue() != 0 || env.Annotations[scaledown.PreSleepReplicasAnnotation] != "2" {
		t.Fatalf("replicaCount = %d, wakes at %q; want asleep, waking at the new minimum 2", env.Spec.ReplicaCountValue(), env.Annotations[scaledown.PreSleepReplicasAnnotation])
	}
}

func TestWakeReplicas_FollowsTheNewScale(t *testing.T) {
	for _, tc := range []struct{ min, max, prior, want int }{
		{3, 3, 1, 3}, {1, 1, 3, 1}, {1, 5, 3, 3}, {1, 2, 4, 2}, {2, 6, 1, 2},
	} {
		svc := &kube.KusoService{Spec: kube.KusoServiceSpec{Scale: &kube.KusoScaleSpec{Min: &tc.min, Max: tc.max}}}
		if got := wakeReplicas(svc, tc.prior); got != tc.want {
			t.Errorf("min %d max %d, slept at %d: wakes at %d, want %d", tc.min, tc.max, tc.prior, got, tc.want)
		}
	}
}
