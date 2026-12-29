package http

import (
	"net/http"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// markStagingCopyOfWeb makes alpha-web-staging the copy the staging env
// group made of web.
func markStagingCopyOfWeb(t *testing.T, g *envScopeRig) {
	t.Helper()
	patch := `{"metadata":{"annotations":{"` + kube.AnnEnvGroupSource + `":"alpha-web"}}}`
	if _, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Patch(t.Context(), "alpha-web-staging", types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
}

var stagingCopy = []struct {
	gvr  schema.GroupVersionResource
	name string
}{{kube.GVRServices, "alpha-web-staging"}, {kube.GVREnvironments, "alpha-web-staging-production"}}

// TestDeleteServiceTakesItsEnvGroupCopies: the staging copy of web runs
// with web's secrets, so deleting web stops it with web, a restore brings
// it back, and a purge removes it and its environment.
func TestDeleteServiceTakesItsEnvGroupCopies(t *testing.T) {
	t.Parallel()
	g, _, bin := binRig(t)
	markStagingCopyOfWeb(t, g)
	admin := g.session(t, "padmin", nil)

	it := binDelete(t, g, admin, "/api/projects/alpha/services/web?withEnvironments=true")
	for _, o := range stagingCopy {
		// The bin marks the service; its environment stops with it.
		if got := g.cr(t, o.gvr, o.name); !got.exists || !got.stopped || o.gvr == kube.GVRServices && got.inBin != it.ID {
			t.Errorf("%s after web's delete: %+v, want kept, stopped and marked %s", o.name, got, it.ID)
		}
	}
	if _, err := bin.Restore(t.Context(), "alpha", it.ID); err != nil {
		t.Fatal(err)
	}
	for _, o := range stagingCopy {
		if got := g.cr(t, o.gvr, o.name); !got.exists || got.stopped || got.inBin != "" {
			t.Errorf("%s after web's restore: %+v, want running and unmarked", o.name, got)
		}
	}

	it = binDelete(t, g, admin, "/api/projects/alpha/services/web?withEnvironments=true")
	if err := bin.Purge(t.Context(), &it, false); err != nil {
		t.Fatal(err)
	}
	for _, o := range append(stagingCopy, struct {
		gvr  schema.GroupVersionResource
		name string
	}{kube.GVRServices, "alpha-web"}) {
		if got := g.cr(t, o.gvr, o.name); got.exists {
			t.Errorf("%s after web's purge: %+v, want gone", o.name, got)
		}
	}
}

// TestDeleteServiceNowTakesItsEnvGroupCopies: a delete that skips the bin
// removes the copies too.
func TestDeleteServiceNowTakesItsEnvGroupCopies(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	markStagingCopyOfWeb(t, g)
	admin := g.session(t, "padmin", nil)
	if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/services/web?now=true&withEnvironments=true", ""); w.Code >= 300 {
		t.Fatalf("delete now: %d %s", w.Code, w.Body)
	}
	for _, o := range stagingCopy {
		if got := g.cr(t, o.gvr, o.name); got.exists {
			t.Errorf("%s after web's delete: %+v, want gone", o.name, got)
		}
	}
	if got := g.cr(t, kube.GVRServices, "alpha-api"); !got.exists {
		t.Error("deleting web took alpha-api, which is no copy of it")
	}
}

// TestDeleteServiceNamesItsCopiesFirst: without withEnvironments nothing is
// deleted, and the answer names the environment and the database that would go.
func TestDeleteServiceNamesItsCopiesFirst(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	markStagingCopyOfWeb(t, g)
	admin := g.session(t, "padmin", nil)
	for _, path := range []string{"/api/projects/alpha/services/web", "/api/projects/alpha/services/web?now=true"} {
		w := call(g.r, admin, http.MethodDelete, path, "")
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "staging") || !strings.Contains(w.Body.String(), "--with-environments") {
			t.Errorf("DELETE %s: %d %s, want 409 naming staging", path, w.Code, w.Body)
		}
		for _, o := range append(stagingCopy, struct {
			gvr  schema.GroupVersionResource
			name string
		}{kube.GVRServices, "alpha-web"}) {
			if got := g.cr(t, o.gvr, o.name); !got.exists || got.stopped || got.inBin != "" {
				t.Errorf("%s after the refused delete: %+v, want untouched", o.name, got)
			}
		}
	}
}
