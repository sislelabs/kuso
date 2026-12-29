package http

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
)

// TestRecycleBinTakesAnEnvironmentsOwnDatabase: "Delete environment" on the
// last service of staging says its database copies go with it. They used to
// keep running, outside the bin. They now go to the bin with the
// environment, come back with it, and are purged with it; a copy another
// environment still uses stays.
func TestRecycleBinTakesAnEnvironmentsOwnDatabase(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	editor, admin := g.session(t, "editor", nil), g.session(t, "padmin", nil)
	if _, err := g.dyn.Resource(kube.GVRAddons).Namespace("kuso").Create(t.Context(), &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": kube.GVRAddons.GroupVersion().String(), "kind": "KusoAddon",
		"metadata": map[string]any{"name": "alpha-db-staging", "namespace": "kuso",
			"labels": map[string]any{kube.LabelProject: "alpha", kube.LabelEnv: "staging"}},
		"spec": map[string]any{"project": "alpha", "kind": "postgres"},
	}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	snapshot := func() map[string]crState {
		out := map[string]crState{}
		for _, gvr := range []schema.GroupVersionResource{kube.GVRAddons, kube.GVREnvironments} {
			l, err := g.dyn.Resource(gvr).Namespace("kuso").List(t.Context(), metav1.ListOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, u := range l.Items {
				out[u.GetName()] = g.cr(t, gvr, u.GetName())
			}
		}
		return out
	}
	changed := func(before, after map[string]crState) []string {
		var out []string
		for name := range maps.Keys(before) {
			if before[name] != after[name] {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}

	before := snapshot()
	it := binDelete(t, g, editor, "/api/projects/alpha/envs/alpha-web-staging-production")
	after := snapshot()
	if got, want := changed(before, after), []string{"alpha-db-staging", "alpha-web-staging-production"}; !slices.Equal(got, want) {
		t.Errorf("the delete changed %v, want %v", got, want)
	}
	for _, name := range []string{"alpha-db-staging", "alpha-web-staging-production"} {
		if s := after[name]; !s.exists || !s.stopped || s.inBin != it.ID {
			t.Errorf("%s after delete: %+v, want kept, stopped and marked %s", name, s, it.ID)
		}
	}

	if w := call(g.r, editor, http.MethodPost, "/api/projects/alpha/trash/environment:alpha-web-staging-production/restore", ""); w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	if got := changed(before, snapshot()); len(got) != 0 {
		t.Errorf("after the restore %v differ from before the delete", got)
	}

	binDelete(t, g, editor, "/api/projects/alpha/envs/alpha-web-staging-production")
	if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/trash/environment:alpha-web-staging-production?confirm=alpha-web-staging-production", ""); w.Code >= 300 {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	if s := g.cr(t, kube.GVRAddons, "alpha-db-staging"); s.exists {
		t.Errorf("alpha-db-staging after purge: %+v, want gone", s)
	}
	if s := g.cr(t, kube.GVREnvironments, "alpha-web-staging-production"); s.exists {
		t.Errorf("alpha-web-staging-production after purge: %+v, want gone", s)
	}

	// qa's copy is still used by alpha-worker-qa.
	before = snapshot()
	binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-web-qa")
	if got, want := changed(before, snapshot()), []string{"alpha-web-qa"}; !slices.Equal(got, want) {
		t.Errorf("deleting one of qa's environments changed %v, want %v", got, want)
	}
}
