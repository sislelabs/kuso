package builds

import (
	"context"
	"errors"
	"strings"
	"testing"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Restarting web's staging restarts the env-group copy that is it.
func TestRestart_ReachesTheGroupsCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t, seedProject("p", "main", "https://x/y", 0), seedService("p", "web"), seedService("p", "web-staging"),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "p-web-staging-production", Namespace: "kuso",
				Labels: map[string]string{kube.LabelProject: "p", kube.LabelService: "web-staging", kube.LabelEnv: "staging"}},
			Spec: kube.KusoEnvironmentSpec{Project: "p", Service: "p-web-staging"},
		}))
	s.Kube.Clientset = k8sfake.NewSimpleClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "p-web-staging-production", Namespace: "kuso"}})

	service, env := s.EnvTarget(ctx, "p", "web", "staging")
	_, e, err := s.Restart(ctx, "p", service, env)
	if err != nil || e.Name != "p-web-staging-production" {
		t.Fatalf("%v %v", e, err)
	}
	if service, env = s.EnvTarget(ctx, "p", "web", "nope"); service != "web" || env != "nope" {
		t.Errorf("an unknown env became %s/%s", service, env)
	}
	if _, err := s.ResolveEnv(ctx, "p", "web", "staging"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "web-staging") {
		t.Errorf("a build for the copy must name it: %v", err)
	}
}
