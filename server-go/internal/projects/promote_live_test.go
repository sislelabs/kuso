package projects

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

// What a wait for the rollout calls done, promotion accepts: the recorder
// that remembers healthy images runs up to half a minute later.
func TestPromoteImage_AcceptsWhatIsServing(t *testing.T) {
	t.Parallel()
	dep := func(image string, want, total, updated, ready int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso"},
			Spec: appsv1.DeploymentSpec{Replicas: &want, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: "app", Image: image}}}}},
			Status: appsv1.DeploymentStatus{Replicas: total, UpdatedReplicas: updated, ReadyReplicas: ready, AvailableReplicas: ready},
		}
	}
	const img = "ghcr.io/acme/web:v1"
	for _, tc := range []struct {
		name string
		dep  *appsv1.Deployment
		want string
	}{
		{"serving", dep(img, 2, 2, 2, 2), ""},
		{"old image", dep("ghcr.io/acme/web:v0", 2, 2, 2, 2), "still rolling out"},
		{"pods not ready", dep(img, 2, 2, 2, 1), "still rolling out"},
		// The new pod can't schedule (or crashloops) while the old one keeps
		// serving: updated and ready both reach 1, counted on different pods.
		{"new pod pending, old pod serving", dep(img, 1, 2, 1, 1), "has not run healthy"},
		{"asleep", dep(img, 0, 0, 0, 0), "asleep or stopped"},
		{"no deployment", nil, "has not run healthy"},
	} {
		s := imageDeployService(t, nil, nil)
		cs := k8sfake.NewSimpleClientset()
		if tc.dep != nil {
			cs = k8sfake.NewSimpleClientset(tc.dep)
		}
		s.Kube.Clientset = cs
		_, err := s.PromoteImage(context.Background(), "alpha", "web", PromoteRequest{From: "staging"})
		if (err == nil) != (tc.want == "") || (err != nil && !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
		// r9b:UX-promote: an editor can't force, so isn't told to.
		if err != nil && strings.Contains(err.Error(), "force") {
			t.Errorf("%s: offers force to a caller who may not: %v", tc.name, err)
		}
		if tc.want != "" {
			_, err = s.PromoteImage(context.Background(), "alpha", "web", PromoteRequest{From: "staging", AllowExec: true})
			if err == nil || !strings.HasSuffix(err.Error(), "or force the promotion") {
				t.Errorf("%s: admin isn't offered force: %v", tc.name, err)
			}
		}
	}
}
