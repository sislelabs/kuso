package projects

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestRolloutPending(t *testing.T) {
	t.Parallel()
	now := time.Now()
	at := func(d time.Duration) *metav1.Time { mt := metav1.NewTime(now.Add(d)); return &mt }
	mk := func() (*kube.KusoEnvironment, *appsv1.Deployment) {
		one := int32(1)
		e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "p-web-production", ManagedFields: []metav1.ManagedFieldsEntry{
			{Manager: "kuso-server", Time: at(-time.Hour)}, {Manager: "helm-operator", Time: at(-50 * time.Minute)},
		}}}
		e.Spec.Image = &kube.KusoImage{Repository: "r/web", Tag: "2"}
		d := &appsv1.Deployment{Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "r/web:2"}}}}}}
		d.Status = appsv1.DeploymentStatus{UpdatedReplicas: 1, AvailableReplicas: 1}
		return e, d
	}
	cases := map[string]struct {
		mut  func(*kube.KusoEnvironment, *appsv1.Deployment, *kube.KusoService)
		want bool
	}{
		"settled": {func(*kube.KusoEnvironment, *appsv1.Deployment, *kube.KusoService) {}, false},
		"saved, operator not there yet": {func(e *kube.KusoEnvironment, _ *appsv1.Deployment, _ *kube.KusoService) {
			e.ManagedFields[0].Time = at(-2 * time.Second)
		}, true},
		"a change that renders nothing stops counting": {func(e *kube.KusoEnvironment, _ *appsv1.Deployment, _ *kube.KusoService) {
			e.ManagedFields[0].Time = at(-applyGrace - time.Second)
		}, false},
		"image not applied":       {func(e *kube.KusoEnvironment, _ *appsv1.Deployment, _ *kube.KusoService) { e.Spec.Image.Tag = "3" }, true},
		"secrets not applied":     {func(e *kube.KusoEnvironment, _ *appsv1.Deployment, _ *kube.KusoService) { e.Spec.SecretsRev = "9" }, true},
		"generation not observed": {func(_ *kube.KusoEnvironment, d *appsv1.Deployment, _ *kube.KusoService) { d.Generation = 5 }, true},
		"ready but not available long enough": {func(_ *kube.KusoEnvironment, d *appsv1.Deployment, _ *kube.KusoService) {
			d.Status.ReadyReplicas, d.Status.AvailableReplicas = 1, 0
		}, true},
		"owed propagation": {func(_ *kube.KusoEnvironment, _ *appsv1.Deployment, s *kube.KusoService) {
			s.Annotations = map[string]string{annPropagation: `{"id":"x"}`}
		}, true},
		"asleep": {func(_ *kube.KusoEnvironment, d *appsv1.Deployment, _ *kube.KusoService) {
			zero := int32(0)
			d.Spec.Replicas, d.Status = &zero, appsv1.DeploymentStatus{}
		}, false},
	}
	for name, c := range cases {
		e, d := mk()
		svc := &kube.KusoService{}
		c.mut(e, d, svc)
		if got := rolloutPending(e, d, svc, now); (got != "") != c.want {
			t.Errorf("%s: rolloutPending = %q, want pending=%v", name, got, c.want)
		}
	}
}
