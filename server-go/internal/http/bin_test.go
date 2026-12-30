package http

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/addons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
	"kuso/server/internal/trash"
)

// binRig is personRig with the recycle bin on.
func binRig(t *testing.T) (*envScopeRig, *db.DB, *trash.Service) {
	t.Helper()
	var bin *trash.Service
	g, d := personRigWith(t, func(deps *Deps) {
		bin = &trash.Service{DB: deps.DB, Kube: deps.Kube, Namespace: "kuso", Projects: deps.Projects, Addons: deps.Addons, Retention: trash.DefaultRetention}
		deps.Trash = bin
	})
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "TrashItem", "ChangeRequest"`); err != nil {
		t.Fatal(err)
	}
	return g, d, bin
}

// restarted is a bin as a new server process has it: nothing but the
// cluster and the database.
func (g *envScopeRig) restarted(d *db.DB) *trash.Service {
	kc := &kube.Client{Clientset: g.cs, Dynamic: g.dyn}
	return &trash.Service{DB: d, Kube: kc, Namespace: "kuso", Projects: projects.New(kc, "kuso"), Addons: addons.New(kc, "kuso"), Retention: trash.DefaultRetention}
}

type crState struct {
	exists, stopped, suspended bool
	inBin                      string
}

func (g *envScopeRig) cr(t *testing.T, gvr schema.GroupVersionResource, name string) crState {
	t.Helper()
	u, err := g.dyn.Resource(gvr).Namespace("kuso").Get(t.Context(), name, metav1.GetOptions{})
	if err != nil {
		return crState{}
	}
	spec, _ := u.Object["spec"].(map[string]any)
	stopped, _ := spec["stopped"].(bool)
	suspended, _ := spec["suspend"].(bool)
	return crState{exists: true, stopped: stopped, suspended: suspended, inBin: u.GetAnnotations()[kube.AnnInBin]}
}

func binDelete(t *testing.T, g *envScopeRig, tok, path string) db.TrashItem {
	t.Helper()
	w := call(g.r, tok, http.MethodDelete, path, "")
	var out struct {
		InBin bool         `json:"inBin"`
		Item  db.TrashItem `json:"item"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || !out.InBin {
		t.Fatalf("DELETE %s: %d %s, want it moved to the bin", path, w.Code, w.Body)
	}
	return out.Item
}

// TestRecycleBinKeepsEveryKind deletes one of each kind: it must stop and
// stay in the cluster, and come back as it was from a bin that only has
// the cluster and the database (a restarted server).
func TestRecycleBinKeepsEveryKind(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()

	for _, tc := range []struct {
		kind, path string
		gvr        schema.GroupVersionResource
		cr         string
		stops      func(crState) bool
		list       string
	}{
		{trash.KindService, "/api/projects/alpha/services/web-staging", kube.GVRServices, "alpha-web-staging",
			func(s crState) bool { return s.stopped }, "/api/projects/alpha/services"},
		{trash.KindEnvironment, "/api/projects/alpha/envs/alpha-web-qa", kube.GVREnvironments, "alpha-web-qa",
			func(s crState) bool { return s.stopped }, "/api/projects/alpha/envs"},
		{trash.KindAddon, "/api/projects/alpha/addons/db-qa?confirm=db-qa", kube.GVRAddons, "alpha-db-qa",
			func(s crState) bool { return s.stopped }, "/api/projects/alpha/addons"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			it := binDelete(t, g, admin, tc.path)
			got := g.cr(t, tc.gvr, tc.cr)
			if !got.exists || !tc.stops(got) || got.inBin != it.ID {
				t.Fatalf("%s after delete: %+v, want kept, stopped and marked %s", tc.cr, got, it.ID)
			}
			if w := call(g.r, admin, http.MethodGet, tc.list, ""); strings.Contains(w.Body.String(), `"`+tc.cr+`"`) {
				t.Errorf("GET %s still lists %s: %s", tc.list, tc.cr, w.Body)
			}
			if _, err := g.restarted(d).Restore(ctx, "alpha", it.ID); err != nil {
				t.Fatal(err)
			}
			if got := g.cr(t, tc.gvr, tc.cr); !got.exists || got.stopped || got.inBin != "" {
				t.Fatalf("%s after restore: %+v, want running and unmarked", tc.cr, got)
			}
			if w := call(g.r, admin, http.MethodGet, tc.list, ""); !strings.Contains(w.Body.String(), `"`+tc.cr+`"`) && tc.kind != trash.KindService {
				t.Errorf("GET %s doesn't list %s after restore: %s", tc.list, tc.cr, w.Body)
			}
		})
	}
	// A service's environments stop with it and start again with it.
	t.Run("service environments", func(t *testing.T) {
		it := binDelete(t, g, admin, "/api/projects/alpha/services/web-staging")
		if got := g.cr(t, kube.GVREnvironments, "alpha-web-staging-production"); !got.stopped {
			t.Errorf("environment of a binned service: %+v, want stopped", got)
		}
		if w := call(g.r, admin, http.MethodPatch, "/api/projects/alpha/services/web-staging", `{"port":8080}`); w.Code != http.StatusConflict {
			t.Errorf("PATCH of a binned service: %d %s, want 409", w.Code, w.Body)
		}
		if _, err := g.restarted(d).Restore(ctx, "alpha", it.ID); err != nil {
			t.Fatal(err)
		}
		if got := g.cr(t, kube.GVREnvironments, "alpha-web-staging-production"); got.stopped {
			t.Errorf("environment after restore: %+v, want started", got)
		}
	})
}

// TestRecycleBinRestoreKeepsWhatWasStopped: an environment, addon or cron
// that was stopped before its delete comes back stopped, not running.
func TestRecycleBinRestoreKeepsWhatWasStopped(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()
	stop := func(gvr schema.GroupVersionResource, name, patch string) {
		t.Helper()
		if _, err := g.dyn.Resource(gvr).Namespace("kuso").Patch(ctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		path string
		gvr  schema.GroupVersionResource
		cr   string
	}{
		{"/api/projects/alpha/envs/alpha-web-qa", kube.GVREnvironments, "alpha-web-qa"},
		{"/api/projects/alpha/addons/db-qa?confirm=db-qa", kube.GVRAddons, "alpha-db-qa"},
	} {
		stop(tc.gvr, tc.cr, `{"spec":{"stopped":true}}`)
		it := binDelete(t, g, admin, tc.path)
		if _, err := g.restarted(d).Restore(ctx, "alpha", it.ID); err != nil {
			t.Fatal(err)
		}
		if got := g.cr(t, tc.gvr, tc.cr); !got.exists || !got.stopped || got.inBin != "" {
			t.Errorf("%s stopped before its delete, after restore: %+v, want stopped and unmarked", tc.cr, got)
		}
	}

	stop(kube.GVRCrons, "alpha-nightly", `{"spec":{"suspend":true}}`)
	stop(kube.GVRAddons, "alpha-db", `{"spec":{"stopped":true}}`)
	it := binDelete(t, g, admin, "/api/projects/alpha?confirm=alpha")
	if _, err := g.restarted(d).Restore(ctx, "alpha", it.ID); err != nil {
		t.Fatal(err)
	}
	if got := g.cr(t, kube.GVRCrons, "alpha-nightly"); !got.suspended || got.inBin != "" {
		t.Errorf("cron suspended before the project's delete, after restore: %+v, want suspended", got)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db"); !got.stopped || got.inBin != "" {
		t.Errorf("addon stopped before the project's delete, after restore: %+v, want stopped", got)
	}
}

// TestRecycleBinProject: a project's delete stops all it has and its
// restore leaves stopped what was stopped before.
func TestRecycleBinProject(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	if _, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Patch(t.Context(), "alpha-api", types.MergePatchType, []byte(`{"spec":{"stopped":true}}`), metav1.PatchOptions{}); err != nil {
		t.Fatal(err)
	}
	it := binDelete(t, g, admin, "/api/projects/alpha?confirm=alpha")
	for _, c := range []struct {
		gvr  schema.GroupVersionResource
		name string
	}{{kube.GVRServices, "alpha-web"}, {kube.GVRServices, "alpha-api"}, {kube.GVRAddons, "alpha-db"}, {kube.GVRAddons, "alpha-db-qa"}} {
		if got := g.cr(t, c.gvr, c.name); !got.exists || !got.stopped || got.inBin != it.ID {
			t.Errorf("%s in a binned project: %+v", c.name, got)
		}
	}
	if got := g.cr(t, kube.GVRCrons, "alpha-nightly"); !got.suspended || got.inBin != it.ID {
		t.Errorf("cron in a binned project: %+v, want suspended", got)
	}
	if got := g.cr(t, kube.GVRProjects, "alpha"); got.inBin != it.ID {
		t.Errorf("project: %+v, want marked", got)
	}
	if w := call(g.r, admin, http.MethodGet, "/api/projects", ""); strings.Contains(w.Body.String(), `"alpha"`) {
		t.Errorf("project list shows a binned project: %s", w.Body)
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/services/web/stop", ""); w.Code != http.StatusConflict {
		t.Errorf("write to a binned project: %d %s, want 409", w.Code, w.Body)
	}
	if w := call(g.r, g.session(t, "editor", nil), http.MethodPost, "/api/projects/alpha/trash/project:alpha/restore", ""); w.Code != http.StatusForbidden {
		t.Errorf("editor restored a project: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/trash/project:alpha/restore", ""); w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	for name, want := range map[string]bool{"alpha-web": false, "alpha-api": true} {
		if got := g.cr(t, kube.GVRServices, name); got.stopped != want || got.inBin != "" {
			t.Errorf("%s after restore: %+v, want stopped=%t", name, got, want)
		}
	}
	if got := g.cr(t, kube.GVRCrons, "alpha-nightly"); got.suspended || got.inBin != "" {
		t.Errorf("cron after restore: %+v", got)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db"); got.stopped || got.inBin != "" {
		t.Errorf("addon after restore: %+v", got)
	}
}

// TestRecycleBinPurge: an item purges by hand, by time, and the bin can
// be skipped; purging what production runs is the project admin's.
func TestRecycleBinPurge(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	admin, editor := g.session(t, "padmin", nil), g.session(t, "editor", nil)
	ctx := t.Context()

	binDelete(t, g, admin, "/api/projects/alpha/addons/db-qa?confirm=db-qa")
	if w := call(g.r, editor, http.MethodDelete, "/api/projects/alpha/trash/addon:db-qa", ""); w.Code != http.StatusBadRequest {
		t.Errorf("purge without confirm: %d %s, want 400", w.Code, w.Body)
	}
	if w := call(g.r, editor, http.MethodDelete, "/api/projects/alpha/trash/addon:db-qa?confirm=db-qa", ""); w.Code != http.StatusNoContent {
		t.Fatalf("purge: %d %s", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db-qa"); got.exists {
		t.Errorf("purged addon still there: %+v", got)
	}

	it := binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-web-qa")
	if _, err := d.ExecContext(ctx, `UPDATE "TrashItem" SET "purgeAt" = $1 WHERE id = $2`, time.Now().Add(-time.Minute), it.ID); err != nil {
		t.Fatal(err)
	}
	bin.PurgeDue(ctx)
	if got := g.cr(t, kube.GVREnvironments, "alpha-web-qa"); got.exists {
		t.Errorf("environment past its time: %+v, want purged", got)
	}
	if items, _ := bin.List(ctx, "alpha"); len(items) != 0 {
		t.Errorf("bin after purges: %+v", items)
	}

	if w := call(g.r, admin, http.MethodDelete, "/api/projects/alpha/addons/db-dev?confirm=db-dev&now=true", ""); w.Code >= 300 || strings.Contains(w.Body.String(), "inBin") {
		t.Errorf("delete now: %d %s", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db-dev"); got.exists {
		t.Errorf("deleted now, still there: %+v", got)
	}

	// web runs production: its item is the project admin's.
	binDelete(t, g, admin, "/api/projects/alpha/services/web")
	for _, rq := range []struct{ method, path string }{
		{http.MethodPost, "/api/projects/alpha/trash/service:web/restore"},
		{http.MethodDelete, "/api/projects/alpha/trash/service:web?confirm=web"},
	} {
		w := call(g.r, editor, rq.method, rq.path, "")
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "production_admin_required") {
			t.Errorf("editor %s %s: %d %s, want production_admin_required", rq.method, rq.path, w.Code, w.Body)
		}
	}
	if items, _ := bin.List(ctx, "alpha"); !slices.ContainsFunc(items, func(i db.TrashItem) bool { return i.Name == "web" }) {
		t.Errorf("an editor took web out of the bin: %+v", items)
	}
}

// TestRecycleBinOneActionPerItem: restores and purges of one item claim it
// first, so of two at once exactly one acts and the other gets 409, and a
// purge holding an old copy of a restored item deletes nothing.
func TestRecycleBinOneActionPerItem(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()

	it := binDelete(t, g, admin, "/api/projects/alpha/addons/db-qa?confirm=db-qa")
	var wg sync.WaitGroup
	start := make(chan struct{})
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if i == 0 {
				_, errs[i] = bin.Restore(ctx, "alpha", it.ID)
			} else {
				errs[i] = bin.Purge(ctx, &it, false)
			}
		}()
	}
	close(start)
	wg.Wait()
	if ok := (errs[0] == nil) != (errs[1] == nil); !ok {
		t.Fatalf("restore and purge at once: %v / %v, want exactly one to act", errs[0], errs[1])
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db-qa"); got.exists == (errs[0] != nil) {
		t.Errorf("addon after the race (restore err %v): %+v", errs[0], got)
	}

	// A purge round's stale copy of an item restored since.
	it = binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-web-qa")
	if _, err := bin.Restore(ctx, "alpha", it.ID); err != nil {
		t.Fatal(err)
	}
	if err := bin.Purge(ctx, &it, false); !errors.Is(err, trash.ErrNotFound) {
		t.Errorf("purge of a restored item: %v, want not found", err)
	}
	if got := g.cr(t, kube.GVREnvironments, "alpha-web-qa"); !got.exists {
		t.Errorf("a stale purge deleted the restored environment")
	}

	// One under way: the second gets 409, and a failed one lets go.
	it = binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-web-qa")
	if err := d.ClaimTrashItem(ctx, it.ID); err != nil {
		t.Fatal(err)
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/trash/"+it.ID+"/restore", ""); w.Code != http.StatusConflict {
		t.Errorf("restore while another runs: %d %s, want 409", w.Code, w.Body)
	}
	if err := d.ReleaseTrashItem(ctx, it.ID); err != nil {
		t.Fatal(err)
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/trash/"+it.ID+"/restore", ""); w.Code != http.StatusOK {
		t.Errorf("restore once free: %d %s", w.Code, w.Body)
	}
}

// D7-3: a write to an environment in the bin is refused like one to a
// service or addon there, on both route forms that name it.
// D7-2: dropping an addon's data right away needs project admin, as
// purging it from the bin does.
func TestRecycleBinGuardsEnvsAndDirectPurge(t *testing.T) {
	t.Parallel()
	g, _, _ := binRig(t)
	admin := g.session(t, "padmin", nil)
	editor := g.session(t, "editor", nil)

	binDelete(t, g, admin, "/api/projects/alpha/envs/alpha-web-qa")
	g.writes()
	w := call(g.r, admin, http.MethodPut, "/api/projects/alpha/services/web/envs/qa/env-vars/LOG_LEVEL", `{"value":"debug"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "recycle bin") {
		t.Errorf("write to a binned env: %d %s, want 409", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Errorf("a write to a binned env changed %v", writes)
	}
	// clients-6: the hint names the bin's own item, and a write that names
	// the env in its body or query is refused like one that has it in the path.
	if !strings.Contains(w.Body.String(), "kuso trash restore alpha environment/alpha-web-qa") {
		t.Errorf("restore hint: %s, want the bin item environment/alpha-web-qa", w.Body)
	}
	for _, c := range [][3]string{
		{http.MethodPost, "/api/projects/alpha/services/web/secrets", `{"key":"BINSEC","value":"v","env":"qa"}`},
		{http.MethodDelete, "/api/projects/alpha/services/web/secrets/BINSEC?env=qa", ""},
		{http.MethodPost, "/api/projects/alpha/services/web/builds", `{"env":"qa"}`},
		// The handlers take the first JSON value and, of a key given twice,
		// the last that isn't null.
		{http.MethodPost, "/api/projects/alpha/services/web/secrets", `{"key":"BINSEC","value":"v","env":"qa"} {"env":"production"}`},
		{http.MethodPost, "/api/projects/alpha/services/web/secrets", `{"key":"BINSEC","value":"v","env":"qa","env":null}`},
		{http.MethodPost, "/api/projects/alpha/services/web/secrets", `{"key":"BINSEC","value":"v","env":"production","env":"qa"}`},
		{http.MethodPost, "/api/projects/alpha/services/web/builds", `{"env":"qa","env":null}`},
		// A live env in the query doesn't cover for the binned one in the body.
		{http.MethodPost, "/api/projects/alpha/services/web/secrets?env=production", `{"key":"BINSEC","value":"v","env":"qa"}`},
	} {
		w := call(g.r, admin, c[0], c[1], c[2])
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "recycle bin") {
			t.Errorf("%s %s %s on a binned env: %d %s, want 409", c[0], c[1], c[2], w.Code, w.Body)
		}
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Errorf("a write naming a binned env changed %v", writes)
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/services/web/secrets", `{"key":"LIVESEC","value":"v","env":"production"}`); w.Code >= 300 {
		t.Errorf("secret on a live env after the guard read its body: %d %s", w.Code, w.Body)
	}

	const purge = "/api/projects/alpha/addons/db-qa?confirm=db-qa&purgeData=true&now=true"
	if w := call(g.r, editor, http.MethodDelete, purge, ""); w.Code != http.StatusForbidden {
		t.Errorf("editor's direct purge: %d %s, want 403", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db-qa"); !got.exists {
		t.Fatalf("an editor's direct purge deleted the addon")
	}
	if w := call(g.r, admin, http.MethodDelete, purge, ""); w.Code >= 300 {
		t.Errorf("admin's direct purge: %d %s", w.Code, w.Body)
	}
	if got := g.cr(t, kube.GVRAddons, "alpha-db-qa"); got.exists {
		t.Errorf("admin's direct purge left the addon")
	}
}

// TestRecycleBinRestoreDuringMove: a restore that lands while the delete is
// still stopping things is refused, instead of putting back half and leaving
// the rest marked under an item it removed (C8-1).
func TestRecycleBinRestoreDuringMove(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	admin := g.session(t, "padmin", nil)
	var once sync.Once
	var during error
	g.dyn.PrependReactor("*", "kusoservices", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetVerb() != "patch" && a.GetVerb() != "update" {
			return false, nil, nil
		}
		once.Do(func() {
			items, err := d.ListTrash(t.Context(), "alpha")
			if err != nil || len(items) != 1 {
				during = fmt.Errorf("bin mid-move: %v %v", items, err)
				return
			}
			// Reactors run under the fake client's lock, so a restore that
			// reaches the cluster here blocks; the claim must refuse it first.
			done := make(chan error, 1)
			go func() { _, err := bin.Restore(t.Context(), "alpha", items[0].ID); done <- err }()
			select {
			case during = <-done:
			case <-time.After(3 * time.Second):
				during = errors.New("the restore ran against the half-moved project")
			}
		})
		return false, nil, nil
	})
	it := binDelete(t, g, admin, "/api/projects/alpha?confirm=alpha")
	if !errors.Is(during, trash.ErrBusy) {
		t.Fatalf("restore during the move: %v, want busy", during)
	}
	if _, err := bin.Restore(t.Context(), "alpha", it.ID); err != nil {
		t.Fatalf("restore after the move: %v", err)
	}
	if got := g.cr(t, kube.GVRProjects, "alpha"); got.inBin != "" {
		t.Errorf("project after restore: %+v", got)
	}
}

// TestRecycleBinPurgeSparesARestoredObject: a control-plane database
// restored to before an item's restore brings its row back; when that row
// comes due, the purge drops the row and leaves the live object alone.
func TestRecycleBinPurgeSparesARestoredObject(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()

	it := binDelete(t, g, admin, "/api/projects/alpha/addons/db-qa?confirm=db-qa")
	saved, err := bin.Get(ctx, "alpha", it.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bin.Restore(ctx, "alpha", it.ID); err != nil {
		t.Fatal(err)
	}
	saved.PurgeAt = time.Now().Add(-time.Minute)
	if err := d.InsertTrashItem(ctx, saved); err != nil {
		t.Fatal(err)
	}
	if err := d.UpdateTrashChanges(ctx, saved.ID, saved.Changes); err != nil {
		t.Fatal(err)
	}
	bin.PurgeDue(ctx)
	if got := g.cr(t, kube.GVRAddons, "alpha-db-qa"); !got.exists || got.inBin != "" {
		t.Errorf("restored addon after its stale item came due: %+v, want it live", got)
	}
	if items, _ := bin.List(ctx, "alpha"); len(items) != 0 {
		t.Errorf("bin after the stale purge: %+v", items)
	}
}

// TestRecycleBinUnmountsAddon: an addon in the bin is stopped, so its
// services' envs stop mounting it (every run waited out wait-for-addons on
// its gone host), and a restore mounts it back exactly as it was.
func TestRecycleBinUnmountsAddon(t *testing.T) {
	t.Parallel()
	g, _, bin := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()
	if err := bin.Addons.RefreshEnvSecrets(ctx, "alpha"); err != nil {
		t.Fatal(err)
	}
	mounts := func() map[string][]string {
		envs, err := bin.Kube.ListKusoEnvironmentsLive(ctx, "kuso", map[string]string{kube.LabelProject: "alpha"})
		if err != nil {
			t.Fatal(err)
		}
		out := map[string][]string{}
		for _, e := range envs {
			out[e.Name] = e.Spec.EnvFromSecrets
		}
		return out
	}
	before := mounts()
	if !slices.Contains(before["alpha-web-production"], "alpha-db-conn") {
		t.Fatalf("fixture: web doesn't mount the addon: %v", before["alpha-web-production"])
	}
	binDelete(t, g, admin, "/api/projects/alpha/addons/db?confirm=db")
	for name, m := range mounts() {
		if slices.Contains(m, "alpha-db-conn") {
			t.Errorf("%s still mounts the binned addon: %v", name, m)
		}
		// Another postgres must not take over DATABASE_URL meanwhile.
		if slices.Contains(m, "alpha-db-dev-conn") && !slices.Contains(before[name], "alpha-db-dev-conn") {
			t.Errorf("%s mounts db-dev in the binned addon's place: %v", name, m)
		}
	}
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/trash/addon:db/restore", ""); w.Code != http.StatusOK {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}
	after := mounts()
	for name, m := range before {
		if !slices.Equal(after[name], m) {
			t.Errorf("%s after restore: %v, want %v", name, after[name], m)
		}
	}
}

// A variable that reads an addon by key (${{ db-dev.KEY }}) stops its next pod
// once the addon's Secret is gone, so neither the delete nor the purge goes
// through unasked, and a forced delete isn't refused again by the bin.
func TestRecycleBinReferencedAddon(t *testing.T) {
	t.Parallel()
	g, d, bin := binRig(t)
	admin := g.session(t, "padmin", nil)
	ctx := t.Context()
	const del = "/api/projects/alpha/addons/db?confirm=db"
	reference := func(on bool) {
		g.patchCR(t, "service", "alpha-web", func(spec map[string]any) {
			spec["envVars"] = []any{}
			if on {
				spec["envVars"] = []any{map[string]any{"name": "DB", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "alpha-db-conn", "key": "DATABASE_URL"}}}}
			}
		})
	}
	refused := func(path string) {
		t.Helper()
		if w := call(g.r, admin, http.MethodDelete, path, ""); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "addon_referenced") || !strings.Contains(w.Body.String(), "service web (DB)") {
			t.Fatalf("DELETE %s: %d %s, want 409 naming the variable", path, w.Code, w.Body)
		}
	}
	reference(true)
	refused(del)

	reference(false)
	it := binDelete(t, g, admin, del)
	reference(true)
	refused("/api/projects/alpha/trash/addon:db?confirm=db")
	if w := call(g.r, admin, http.MethodPost, "/api/projects/alpha/trash/"+it.ID+"/restore", ""); w.Code >= 300 {
		t.Fatalf("restore: %d %s", w.Code, w.Body)
	}

	it = binDelete(t, g, admin, del+"&force=true")
	if _, err := d.ExecContext(ctx, `UPDATE "TrashItem" SET "purgeAt" = $1 WHERE id = $2`, time.Now().Add(-time.Minute), it.ID); err != nil {
		t.Fatal(err)
	}
	bin.PurgeDue(ctx)
	if g.cr(t, kube.GVRAddons, "alpha-db").exists {
		t.Error("the bin refused an addon whose delete was forced")
	}
}
