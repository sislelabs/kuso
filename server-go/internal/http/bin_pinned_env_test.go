package http

import (
	"net/http"
	"testing"

	"kuso/server/internal/kube"
)

// An environment that keeps its own stopped setting doesn't stop with its
// service, so the bin has to stop it, and a restore has to start it again.
func TestRecycleBinStopsEnvironmentsThatKeepTheirOwnStopped(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/api/projects/alpha/services/web", "/api/projects/alpha?confirm=alpha"} {
		t.Run(path, func(t *testing.T) {
			g, _, bin := binRig(t)
			admin := g.session(t, "padmin", nil)
			if w := call(g.r, admin, http.MethodPatch, "/api/projects/alpha/services/web/envs/qa/overrides", `{"set":{"stopped":false}}`); w.Code != http.StatusOK {
				t.Fatal(w.Code, w.Body)
			}
			it := binDelete(t, g, admin, path)
			if got := g.cr(t, kube.GVREnvironments, "alpha-web-qa"); !got.stopped || got.inBin != it.ID {
				t.Errorf("environment of what is in the bin: %+v, want stopped and marked %s", got, it.ID)
			}
			if _, err := bin.Restore(t.Context(), "alpha", it.ID); err != nil {
				t.Fatal(err)
			}
			if got := g.cr(t, kube.GVREnvironments, "alpha-web-qa"); got.stopped || got.inBin != "" {
				t.Errorf("environment after restore: %+v, want running and unmarked", got)
			}
		})
	}
}
