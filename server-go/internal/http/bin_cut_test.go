package http

import (
	"errors"
	"net/http"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/trash"
)

// TestRecycleBinDeleteCutShort: a delete whose server was killed after it
// stopped the service and before it marked it. The row stays claimed, and the
// dead server's lock stays behind.
func TestRecycleBinDeleteCutShort(t *testing.T) {
	t.Parallel()
	const svc, item = "/api/projects/alpha/services/web-staging", "/api/projects/alpha/trash/service:web-staging"
	setup := func(t *testing.T) (*envScopeRig, *trash.Service, string, func(int, string, string)) {
		g, d, bin := binRig(t)
		admin := g.session(t, "padmin", nil)
		it := binDelete(t, g, admin, svc)
		if _, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Patch(t.Context(), "alpha-web-staging", types.MergePatchType,
			[]byte(`{"metadata":{"annotations":{"`+kube.AnnInBin+`":null,"`+kube.AnnInBinItem+`":null}}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := d.ExecContext(t.Context(), `UPDATE "TrashItem" SET "claimedAt" = now()`); err != nil {
			t.Fatal(err)
		}
		return g, bin, it.ID, func(code int, method, path string) {
			t.Helper()
			if w := call(g.r, admin, method, path, ""); w.Code != code {
				t.Errorf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, code)
			}
		}
	}
	// dead leaves the lock of a holder that stopped renewing it.
	dead := func(t *testing.T, g *envScopeRig) {
		t.Helper()
		if _, err := g.cs.CoreV1().Secrets("kuso").Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: trash.LockName("alpha", trash.KindService, "web-staging") + addonop.LockSuffix, Namespace: "kuso",
			Labels: map[string]string{"kuso.sislelabs.com/addon-operation": "true"}}}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("delete again finishes it", func(t *testing.T) {
		g, bin, id, do := setup(t)
		dead(t, g)
		do(http.StatusConflict, http.MethodDelete, item+"?confirm=web-staging")
		if got := g.cr(t, kube.GVRServices, "alpha-web-staging"); !got.exists {
			t.Fatal("the purge deleted a service that is not in the bin")
		}
		do(http.StatusOK, http.MethodDelete, svc)
		if got := g.cr(t, kube.GVRServices, "alpha-web-staging"); got.inBin != id || !got.stopped {
			t.Errorf("after the second delete: %+v, want it in the bin under %s", got, id)
		}
		if _, err := bin.Restore(t.Context(), "alpha", id); err != nil {
			t.Fatal(err)
		}
		if got := g.cr(t, kube.GVRServices, "alpha-web-staging"); got.stopped || got.inBin != "" {
			t.Errorf("after the restore: %+v, want it running as before the first delete", got)
		}
	})
	t.Run("delete again when all was marked", func(t *testing.T) {
		g, d, _ := binRig(t)
		admin := g.session(t, "padmin", nil)
		it := binDelete(t, g, admin, svc)
		if _, err := d.ExecContext(t.Context(), `UPDATE "TrashItem" SET "claimedAt" = now()`); err != nil {
			t.Fatal(err)
		}
		dead(t, g)
		binDelete(t, g, admin, svc)
		if got := g.cr(t, kube.GVRServices, "alpha-web-staging"); got.inBin != it.ID || !got.stopped {
			t.Errorf("after the second delete: %+v, want it still in the bin under %s", got, it.ID)
		}
	})
	t.Run("restore undoes it", func(t *testing.T) {
		g, _, _, do := setup(t)
		dead(t, g)
		do(http.StatusOK, http.MethodPost, item+"/restore")
		if got := g.cr(t, kube.GVRServices, "alpha-web-staging"); got.stopped {
			t.Errorf("after the restore: %+v, want it running", got)
		}
	})
	t.Run("no sign that the holder died", func(t *testing.T) {
		_, _, _, do := setup(t)
		do(http.StatusConflict, http.MethodDelete, svc)
		do(http.StatusConflict, http.MethodPost, item+"/restore")
	})
}

// TestRecycleBinPurgeSaysNothingWasDeleted: purging an item whose object was
// restored since must not report success.
func TestRecycleBinPurgeSaysNothingWasDeleted(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	ctx := t.Context()
	it := binDelete(t, g, g.session(t, "padmin", nil), "/api/projects/alpha/addons/db-qa?confirm=db-qa")
	saved, err := bin.Get(ctx, "alpha", it.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bin.Restore(ctx, "alpha", it.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertTrashItem(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := bin.Purge(ctx, saved, false); !errors.Is(err, trash.ErrNotPurged) {
		t.Errorf("purge of a live addon: %v, want it to say that nothing was deleted", err)
	}
	if items, _ := bin.List(ctx, "alpha"); len(items) != 0 {
		t.Errorf("the item is still listed: %+v", items)
	}
}

// TestRecycleBinSweepsLateCreates: what a create that raced the delete left
// running goes into the bin with its parent, and comes back with it.
func TestRecycleBinSweepsLateCreates(t *testing.T) {
	t.Parallel()
	type obj struct {
		gvr        schema.GroupVersionResource
		name, spec string
	}
	service := obj{kube.GVRServices, "alpha-late", `{"project":"alpha"}`}
	addon := obj{kube.GVRAddons, "alpha-latedb", `{"project":"alpha","kind":"redis"}`}
	cron := obj{kube.GVRCrons, "alpha-web-late", `{"project":"alpha","service":"alpha-web","schedule":"0 * * * *"}`}
	env := obj{kube.GVREnvironments, "alpha-web-late", `{"project":"alpha","service":"alpha-web","kind":"custom"}`}
	for _, tc := range []struct {
		parent, path string
		late         []obj
	}{
		{"project", "/api/projects/alpha?confirm=alpha", []obj{service, addon, cron, env}},
		{"service", "/api/projects/alpha/services/web", []obj{cron, env}},
	} {
		t.Run(tc.parent, func(t *testing.T) {
			g, _, bin := binRig(t)
			ctx := t.Context()
			it := binDelete(t, g, g.session(t, "padmin", nil), tc.path)
			kinds := map[string]string{"kusoservices": "KusoService", "kusoaddons": "KusoAddon", "kusocrons": "KusoCron", "kusoenvironments": "KusoEnvironment"}
			for _, o := range tc.late {
				body := `{"apiVersion":"application.kuso.sislelabs.com/v1alpha1","kind":"` + kinds[o.gvr.Resource] + `","metadata":{"name":"` + o.name +
					`","namespace":"kuso","labels":{"kuso.sislelabs.com/project":"alpha"}},"spec":` + o.spec + `}`
				if _, err := g.dyn.Resource(o.gvr).Namespace("kuso").Create(ctx, unstructuredJSON(t, body), metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			bin.Sweep(ctx)
			for _, o := range tc.late {
				if got := g.cr(t, o.gvr, o.name); got.inBin != it.ID || !got.stopped && !got.suspended && o.gvr != kube.GVRServices {
					t.Errorf("%s %s after the sweep: %+v, want it stopped under %s", o.gvr.Resource, o.name, got, it.ID)
				}
			}
			if _, err := bin.Restore(ctx, "alpha", it.ID); err != nil {
				t.Fatal(err)
			}
			for _, o := range tc.late {
				if got := g.cr(t, o.gvr, o.name); got.inBin != "" || got.stopped || got.suspended {
					t.Errorf("%s %s after the restore: %+v, want it running", o.gvr.Resource, o.name, got)
				}
			}
			bin.Sweep(ctx)
			if got := g.cr(t, kube.GVRServices, "alpha-web"); got.stopped {
				t.Errorf("a sweep stopped a restored service: %+v", got)
			}
		})
	}
}

func unstructuredJSON(t *testing.T, body string) *unstructured.Unstructured {
	t.Helper()
	u := &unstructured.Unstructured{}
	if err := u.UnmarshalJSON([]byte(body)); err != nil {
		t.Fatal(err)
	}
	return u
}
