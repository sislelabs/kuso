package http

import (
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// What an editor may do to production has to work on a service that has crons
// and workers following it.
func TestEditorServesProductionWithFollowers(t *testing.T) {
	t.Parallel()
	cr := func(kind, name string, labels, annos, spec map[string]any) *unstructured.Unstructured {
		spec["project"] = "alpha"
		labels[kube.LabelProject] = "alpha"
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind, "spec": spec,
			"metadata": map[string]any{"name": name, "namespace": "kuso", "labels": labels, "annotations": annos},
		}}
	}
	for _, c := range []struct{ path, body string }{
		{"services/web/builds/b-old/rollback", `{"env":"production"}`},
		{"services/web/restart", `{"env":"production"}`},
		{"services/web/wake", `{"env":"production"}`},
		{"services/web/builds", `{"branch":"main"}`},
		{"services/web/builds/b-old/retry-release", `{}`},
		{"services/web/promote", `{"from":"qa","to":"production"}`},
		{"services/web/crons/nightly/run", `{}`},
		{"crons/nightly/run", `{}`},
	} {
		t.Run(c.path, func(t *testing.T) {
			g, _ := personRig(t)
			for _, svc := range []string{"web", "worker"} {
				if _, err := g.dyn.Resource(kube.GVRCrons).Namespace("kuso").Create(t.Context(), cr("KusoCron", "alpha-"+svc+"-nightly", map[string]any{}, map[string]any{},
					map[string]any{"service": "alpha-" + svc, "kind": "service", "schedule": "0 3 * * *", "image": map[string]any{"repository": "r/alpha/web", "tag": "t"}}), metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := g.dyn.Resource(kube.GVRBuilds).Namespace("kuso").Create(t.Context(), cr("KusoBuild", "b-old",
				map[string]any{kube.LabelService: "alpha-web"}, map[string]any{"kuso.sislelabs.com/build-phase": "succeeded"},
				map[string]any{"service": "alpha-web", "branch": "main", "done": true, "image": map[string]any{"repository": "r/alpha/web", "tag": "t0"}}), metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			w := call(g.r, g.session(t, "editor", nil), "POST", "/api/projects/alpha/"+c.path, c.body)
			if w.Code == http.StatusForbidden || strings.HasSuffix(c.path, "/rollback") && w.Code >= 300 {
				t.Errorf("%d %s", w.Code, w.Body)
			}
			want := "t"
			if strings.HasSuffix(c.path, "/rollback") {
				want = "t0"
			}
			for _, svc := range []string{"web", "worker"} {
				u, err := g.dyn.Resource(kube.GVRCrons).Namespace("kuso").Get(t.Context(), "alpha-"+svc+"-nightly", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				if tag, _, _ := unstructured.NestedString(u.Object, "spec", "image", "tag"); tag != want {
					t.Errorf("the cron of %s runs %s, want %s", svc, tag, want)
				}
			}
		})
	}
}

// Promoting an image service writes the service's own image too. An editor
// may move it to an image another environment of the service runs; a tag
// nothing runs stays the project admin's.
func TestEditorPromotesAnImageService(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	g.patchCR(t, "service", "alpha-web", func(sp map[string]any) {
		sp["runtime"] = "image"
		sp["image"] = map[string]any{"repository": "r/alpha/web", "tag": "t"}
	})
	g.patchCR(t, "env", "alpha-web-qa", func(sp map[string]any) {
		sp["image"] = map[string]any{"repository": "r/alpha/web", "tag": "t2"}
	})
	one := int32(1)
	if _, err := g.cs.AppsV1().Deployments("kuso").Create(t.Context(), &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-qa", Namespace: "kuso"},
		Spec: appsv1.DeploymentSpec{Replicas: &one, Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "app", Image: "r/alpha/web:t2"}}}}},
		Status: appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	editor := g.session(t, "editor", nil)
	if w := call(g.r, editor, "PUT", "/api/projects/alpha/services/web/envs/production/image", `{"tag":"t9","skipImageCheck":true}`); w.Code != http.StatusForbidden {
		t.Errorf("picked tag on production: %d %s", w.Code, w.Body)
	}
	// S9h-1: only a tag production has run; a new one needs a project admin.
	if w := call(g.r, editor, "POST", "/api/projects/alpha/services/web/promote", `{"from":"qa"}`); w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "kuso promote alpha web --from qa") {
		t.Errorf("promote a tag production never ran: %d %s", w.Code, w.Body)
	}
	markLive(t, g, "alpha-web-production", "r/alpha/web:t2")
	if w := call(g.r, editor, "POST", "/api/projects/alpha/services/web/promote", `{"from":"qa"}`); w.Code >= 300 {
		t.Fatalf("promote: %d %s", w.Code, w.Body)
	}
	if tag := g.env(t, "alpha-web-production").Spec.Image.Tag; tag != "t2" {
		t.Errorf("production runs %s, want t2", tag)
	}
	u, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), "alpha-web", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if tag, _, _ := unstructured.NestedString(u.Object, "spec", "image", "tag"); tag != "t2" {
		t.Errorf("the service names %s, want t2", tag)
	}
	g.editorsMayEditProduction(true)
	if w := call(g.r, editor, "PATCH", "/api/projects/alpha/services/web", `{"image":{"repository":"r/alpha/web","tag":"t9"}}`); w.Code != http.StatusForbidden {
		t.Errorf("a tag nothing runs: %d %s", w.Code, w.Body)
	}
}
