package reconcilehealth

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func TestTraefikNoExternalName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		// As the pinned chart renders it.
		{"set", []string{"--providers.kubernetesingress", "--providers.kubernetesingress.allowExternalNameServices=true"}, false},
		{"missing", []string{"--providers.kubernetesingress"}, true},
		{"off", []string{"--providers.kubernetesingress.allowExternalNameServices=false"}, true},
		{"from a file", []string{"--configFile=/etc/traefik.yaml"}, false},
	} {
		cs := fake.NewSimpleClientset(&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"},
			Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Args: tc.args}}}}},
		})
		if _, got := (&Scanner{Kube: &kube.Client{Clientset: cs}}).traefikNoExternalName(t.Context()); got != tc.want {
			t.Errorf("%s: flagged=%v, want %v", tc.name, got, tc.want)
		}
	}
	if _, got := (&Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset()}}).traefikNoExternalName(t.Context()); got {
		t.Error("flagged without a Traefik to read")
	}
}
