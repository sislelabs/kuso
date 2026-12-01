package http

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"kuso/server/internal/kube"
)

// What an editor may do to production has to work on a service that has crons
// and workers following it.
func TestEditorServesProductionWithFollowers(t *testing.T) {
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
