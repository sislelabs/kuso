package http

import (
	"net/http"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
	"kuso/server/internal/trash"
)

// TestRecycleBinKeepsEnvGroup: deleting a whole environment (the env
// switcher's "Delete staging…", an editor's to make) keeps its
// environments, services and addons stopped in the bin, and a restore
// brings all of them back.
func TestRecycleBinKeepsEnvGroup(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	editor, admin := g.session(t, "editor", nil), g.session(t, "padmin", nil)
	type obj struct {
		gvr  schema.GroupVersionResource
		name string
	}
	for _, tc := range []struct {
		group, who string
		held       []obj
	}{
		// production mounts one of qa's addons, so qa is an admin's to delete.
		{"qa", admin, []obj{{kube.GVREnvironments, "alpha-web-qa"}, {kube.GVREnvironments, "alpha-worker-qa"}, {kube.GVRAddons, "alpha-db-qa"}}},
		{"staging", editor, []obj{{kube.GVREnvironments, "alpha-web-staging-production"}, {kube.GVRServices, "alpha-web-staging"}}},
	} {
		t.Run(tc.group, func(t *testing.T) {
			it := binDelete(t, g, tc.who, "/api/projects/alpha/env-groups/"+tc.group+"?confirm="+tc.group)
			if it.Kind != trash.KindEnvGroup || it.Name != tc.group {
				t.Fatalf("bin item %+v, want envgroup/%s", it, tc.group)
			}
			for _, o := range tc.held {
				if got := g.cr(t, o.gvr, o.name); !got.exists || !got.stopped || got.inBin != it.ID {
					t.Errorf("%s after delete: %+v, want kept, stopped and marked %s", o.name, got, it.ID)
				}
			}
			if w := call(g.r, tc.who, http.MethodGet, "/api/projects/alpha/env-groups", ""); strings.Contains(w.Body.String(), `"name":"`+tc.group+`"`) {
				t.Errorf("env-groups still lists %s: %s", tc.group, w.Body)
			}
			if w := call(g.r, tc.who, http.MethodGet, "/api/projects/alpha/trash", ""); !strings.Contains(w.Body.String(), it.ID) {
				t.Errorf("the bin doesn't list %s: %s", tc.group, w.Body)
			}
			if w := call(g.r, tc.who, http.MethodPost, "/api/projects/alpha/env-groups", `{"name":"`+tc.group+`"}`); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "recycle bin") {
				t.Errorf("re-creating %s while it is in the bin: %d %s", tc.group, w.Code, w.Body)
			}

			if w := call(g.r, tc.who, http.MethodPost, "/api/projects/alpha/trash/envgroup:"+tc.group+"/restore", ""); w.Code != http.StatusOK {
				t.Fatalf("restore: %d %s", w.Code, w.Body)
			}
			for _, o := range tc.held {
				if got := g.cr(t, o.gvr, o.name); !got.exists || got.stopped || got.inBin != "" {
					t.Errorf("%s after restore: %+v, want running and unmarked", o.name, got)
				}
			}
			if w := call(g.r, tc.who, http.MethodGet, "/api/projects/alpha/env-groups", ""); !strings.Contains(w.Body.String(), `"name":"`+tc.group+`"`) {
				t.Errorf("env-groups doesn't list %s after restore: %s", tc.group, w.Body)
			}

			// Purging it is the delete the bin held back.
			binDelete(t, g, tc.who, "/api/projects/alpha/env-groups/"+tc.group+"?confirm="+tc.group)
			if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/trash/envgroup:"+tc.group+"?confirm="+tc.group, ""); w.Code >= 300 {
				t.Fatalf("purge: %d %s", w.Code, w.Body)
			}
			for _, o := range tc.held {
				if got := g.cr(t, o.gvr, o.name); got.exists {
					t.Errorf("%s after purge: %+v, want gone", o.name, got)
				}
			}
		})
	}
}
