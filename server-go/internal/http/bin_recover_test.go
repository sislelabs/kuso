package http

import (
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/trash"
)

// A control-plane database restored to a dump from before a delete keeps
// the objects marked in the bin but loses the item: restore 404'd, every
// write 409'd and the database stayed stopped for good.
func TestRecycleBinRecoversItemsLostToADatabaseRestore(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()
	loseBin := func() {
		t.Helper()
		if _, err := d.ExecContext(ctx, `DELETE FROM "TrashItem"`); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("addon", func(t *testing.T) {
		it := binDelete(t, g, admin, "/api/projects/alpha/addons/db-qa?confirm=db-qa")
		loseBin()
		restore := "/api/projects/alpha/trash/" + it.ID + "/restore"
		if w := call(g.r, admin, http.MethodPost, restore, ""); w.Code != http.StatusNotFound {
			t.Fatalf("setup: restore with the item lost: %d %s, want 404", w.Code, w.Body)
		}

		before := time.Now()
		g.restarted(d).Recover(ctx)
		w := call(g.r, admin, http.MethodGet, "/api/projects/alpha/trash", "")
		if !strings.Contains(w.Body.String(), it.ID) || !strings.Contains(w.Body.String(), `"db-qa"`) {
			t.Fatalf("bin after recovery: %s, want item %s back", w.Body, it.ID)
		}
		got, err := d.GetTrashItem(ctx, it.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Kind != trash.KindAddon || got.Name != "db-qa" || got.PurgeAt.Before(before.Add(trash.DefaultRetention-time.Minute)) {
			t.Errorf("rebuilt item: %+v, want the addon with a full retention from now", got)
		}
		if w := call(g.r, admin, http.MethodPost, restore, ""); w.Code != http.StatusOK {
			t.Fatalf("restore after recovery: %d %s", w.Code, w.Body)
		}
		if st := g.cr(t, kube.GVRAddons, "alpha-db-qa"); st.stopped || st.inBin != "" {
			t.Fatalf("addon after restore: %+v, want running and unmarked", st)
		}
		if w := call(g.r, admin, http.MethodGet, "/api/projects/alpha/addons", ""); !strings.Contains(w.Body.String(), `"alpha-db-qa"`) {
			t.Errorf("addon list after restore: %s", w.Body)
		}
	})

	// A rebuilt project item restarts what it stopped and leaves stopped
	// what was stopped before the delete.
	t.Run("project", func(t *testing.T) {
		if _, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Patch(ctx, "alpha-api", types.MergePatchType, []byte(`{"spec":{"stopped":true}}`), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		it := binDelete(t, g, admin, "/api/projects/alpha?confirm=alpha")
		loseBin()
		g.restarted(d).Recover(ctx)
		if _, err := g.restarted(d).Restore(ctx, "alpha", it.ID); err != nil {
			t.Fatalf("restore after recovery: %v", err)
		}
		for name, want := range map[string]bool{"alpha-web": false, "alpha-api": true} {
			if st := g.cr(t, kube.GVRServices, name); st.stopped != want || st.inBin != "" {
				t.Errorf("%s after restore: %+v, want stopped=%t", name, st, want)
			}
		}
		if st := g.cr(t, kube.GVRCrons, "alpha-nightly"); st.suspended || st.inBin != "" {
			t.Errorf("cron after restore: %+v", st)
		}
		if st := g.cr(t, kube.GVRProjects, "alpha"); st.inBin != "" {
			t.Errorf("project after restore: %+v", st)
		}
	})

	// An object whose item is still there is left alone.
	t.Run("kept item untouched", func(t *testing.T) {
		it := binDelete(t, g, admin, "/api/projects/alpha/addons/db-qa?confirm=db-qa")
		g.restarted(d).Recover(ctx)
		items, err := d.ListTrash(ctx, "alpha")
		// Postgres keeps microseconds; the delete's reply has the clock's nanoseconds.
		if err != nil || len(items) != 1 || items[0].ID != it.ID || items[0].PurgeAt.Sub(it.PurgeAt).Abs() > time.Microsecond {
			t.Fatalf("bin = %+v, %v; want only the untouched %s", items, err, it.ID)
		}
	})
}
