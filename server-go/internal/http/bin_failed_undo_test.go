package http

import (
	"errors"
	"net/http"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// The kube API was down for the delete and for taking it back. Once it is up
// again the service must not stay "busy" for an hour.
func TestRecycleBinDeleteWhoseUndoFailedCanBeRepeated(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	down := true
	fail := func(k8stesting.Action) (bool, runtime.Object, error) {
		return down, nil, errors.New("etcdserver: request timed out")
	}
	g.dyn.PrependReactor("update", "kusoservices", fail)
	g.dyn.PrependReactor("patch", "kusoservices", fail)
	const path = "/api/projects/alpha/services/web"
	if w := call(g.r, admin, http.MethodDelete, path, ""); w.Code < 500 {
		t.Fatalf("delete with the kube API down: %d %s", w.Code, w.Body)
	}
	down = false
	it := binDelete(t, g, admin, path)
	if got := g.cr(t, kube.GVRServices, "alpha-web"); got.inBin != it.ID || !got.stopped {
		t.Errorf("after the repeated delete: %+v, want stopped and in the bin", got)
	}
}
