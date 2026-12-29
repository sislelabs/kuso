package http

import (
	"net/http"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// An environment added under the name of a group that is in the bin would
// carry the group's label, so it would be stopped and purged with it.
func TestRecycleBinHoldsAGroupsNameForSingleEnvironments(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	const envs, body = "/api/projects/alpha/services/worker/envs", `{"name":"staging","branch":"staging"}`
	binDelete(t, g, admin, "/api/projects/alpha/env-groups/staging?confirm=staging")
	w := call(g.r, admin, http.MethodPost, envs, body)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "kuso trash purge alpha envgroup/staging") {
		t.Errorf("add staging to one service while the group is in the bin: %d %s", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVREnvironments, "alpha-worker-staging"); got.exists {
		t.Error("it was created all the same")
	}
	if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/trash/envgroup:staging?confirm=staging", ""); w.Code >= 300 {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, admin, http.MethodPost, envs, body); w.Code != http.StatusCreated {
		t.Errorf("add staging once the group is purged: %d %s", w.Code, w.Body)
	}
}
