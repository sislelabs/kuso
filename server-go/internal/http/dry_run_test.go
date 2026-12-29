package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/actor"
	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func (g *envScopeRig) hasService(t *testing.T, cr string) bool {
	t.Helper()
	_, err := g.dyn.Resource(kube.GVRServices).Namespace("kuso").Get(t.Context(), cr, metav1.GetOptions{})
	return err == nil
}

// lastAudit is the id of the newest audit row.
func lastAudit(t *testing.T, d *db.DB) (id int64) {
	t.Helper()
	if err := d.QueryRowContext(t.Context(), `SELECT COALESCE(max(id), 0) FROM "Audit"`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func inSession(r http.Handler, tok, session, method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set(actor.SessionHeader, session)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// recordingRig keeps revisions as the server does.
func recordingRig(t *testing.T) (*envScopeRig, *db.DB) {
	g, d := personRigWith(t, func(deps *Deps) {
		deps.Projects.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
			_ = deps.DB.InsertRevision(ctx, db.Revision{Project: project, Kind: kind, Name: name, Actor: auth.ActorName(ctx), Summary: summary, Snapshot: snapshot})
		}
	})
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
		t.Fatal(err)
	}
	return g, d
}

const dryRunFile = "project: alpha\nservices:\n  - name: made\n    runtime: image\n    image: {repository: nginx, tag: \"1\"}\n    port: 80\n"

// Every route reads dryRun the same way: both spellings of true preview, and
// what is neither true nor false changes nothing.
func TestDryRunIsReadTheSameEverywhere(t *testing.T) {
	t.Parallel()
	g, d := recordingRig(t)
	owner := g.session(t, "owner", nil)
	const session = "claude-code:dry"
	for _, p := range []string{"7001", "7002"} {
		if w := inSession(g.r, owner, session, http.MethodPatch, "/api/projects/alpha/services/api", `{"port":`+p+`}`); w.Code != http.StatusOK {
			t.Fatalf("set port: %d %s", w.Code, w.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	var revs []struct{ ID string }
	w := call(g.r, owner, http.MethodGet, "/api/projects/alpha/revisions/service/api", "")
	if err := json.Unmarshal(w.Body.Bytes(), &revs); err != nil || len(revs) == 0 {
		t.Fatalf("revisions: %s %v", w.Body, err)
	}
	routes := map[string]struct{ path, body string }{
		"POST /api/projects/{project}/apply":                      {"/api/projects/alpha/apply", dryRunFile},
		"POST /api/projects/{project}/services/{service}/changes": {"/api/projects/alpha/services/web/changes", `{"envSet":[{"name":"DRY","value":"x"}]}`},
		"PATCH /api/projects/{project}/addons/{addon}":            {"/api/projects/alpha/addons/db-dev", `{"backup":{"retentionDays":11}}`},
		"POST /api/projects/{project}/revisions/{id}/revert":      {"/api/projects/alpha/revisions/" + revs[0].ID + "/revert?mode=undo", ""},
		"POST /api/sessions/{session}/undo":                       {"/api/sessions/" + session + "/undo", ""},
		"POST /api/admin/restore/state":                           {"/api/admin/restore/state", "x"},
		// These have no preview.
		"POST restart":   {"/api/projects/alpha/services/web/restart", `{"env":"production"}`},
		"DELETE service": {"/api/projects/alpha/services/web", ""},
	}
	for route := range oaDryRun {
		if _, ok := routes[route]; !ok {
			t.Errorf("%s previews and isn't tried here", route)
		}
	}
	g.writes()
	for route, c := range routes {
		method, _, _ := strings.Cut(route, " ")
		sep := "?"
		if strings.Contains(c.path, "?") {
			sep = "&"
		}
		before := lastAudit(t, d)
		for _, q := range []string{"dryRun=true", "dryRun=1", "dryRun=yes", "dryRun=", "dryRun=TRUE", "dryRun=false&dryRun=true", "dryRun=0&dryrun=1", "dryRun=true;x"} {
			w := call(g.r, owner, method, c.path+sep+q, c.body)
			want := http.StatusBadRequest
			if (q == "dryRun=true" || q == "dryRun=1") && oaDryRun[route] != "" {
				want = http.StatusOK
			}
			// The archive in this body is no archive, whichever way it is read.
			if w.Code != want && !strings.HasSuffix(route, "/restore/state") {
				t.Errorf("%s?%s: %d %s, want %d", route, q, w.Code, w.Body, want)
			}
			if wr := g.writes(); len(wr) > 0 {
				t.Errorf("%s?%s changed the cluster: %v", route, q, wr)
			}
		}
		if lastAudit(t, d) != before {
			t.Errorf("%s: a preview left an audit row", route)
		}
	}
	for _, q := range []string{"", "?dryRun=false", "?dryRun=0"} {
		before := lastAudit(t, d)
		w := call(g.r, owner, http.MethodPatch, "/api/projects/alpha/addons/db-dev"+q, `{"backup":{"retentionDays":1`+string(rune('2'+len(q)%7))+`}}`)
		if w.Code != http.StatusOK || len(g.writes()) == 0 || lastAudit(t, d) == before {
			t.Errorf("PATCH addon%s: %d %s; want the change made and audited", q, w.Code, w.Body)
		}
	}
}

// A fix's preview names a value it replaces, leaves no audit row, and its
// plan runs only the value it was shown for.
func TestFixPreviewIsWhatRuns(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	tok := g.session(t, "padmin", nil)
	fix := func(body string) (*httptest.ResponseRecorder, struct{ Plan, PlanID string }) {
		w := call(g.r, tok, http.MethodPost, "/api/projects/alpha/fixes/add-missing-var", body)
		var p struct{ Plan, PlanID string }
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		return w, p
	}
	before := lastAudit(t, d)
	_, old := fix(`{"target":"web","key":"INHERITED","value":"one","dryRun":true}`)
	_, fresh := fix(`{"target":"web","key":"BRAND_NEW","value":"one","dryRun":true}`)
	_, blank := fix(`{"target":"web","key":"BRAND_NEW","dryRun":true}`)
	_, scoped := fix(`{"target":"web","env":"qa","key":"INHERITED","value":"one","dryRun":true}`)
	if !strings.HasPrefix(old.Plan, "Replace") || !strings.HasPrefix(scoped.Plan, "Replace") || !strings.HasPrefix(fresh.Plan, "Set BRAND_NEW on") {
		t.Errorf("plans: %q, %q, %q", old.Plan, scoped.Plan, fresh.Plan)
	}
	if lastAudit(t, d) != before {
		t.Error("a preview left an audit row")
	}
	if w, _ := fix(`{"target":"web","key":"BRAND_NEW","value":"two","planId":"` + fresh.PlanID + `"}`); w.Code != http.StatusConflict {
		t.Errorf("another value under the plan of the first: %d %s", w.Code, w.Body)
	}
	if w, _ := fix(`{"target":"web","key":"BRAND_NEW","value":"two","planId":"` + blank.PlanID + `"}`); w.Code != http.StatusOK {
		t.Errorf("a value typed next to the plan: %d %s", w.Code, w.Body)
	}
}

// Two people under one session label: undoing one's own changes leaves the
// other's.
func TestSessionUndoKeepsTeammatesChange(t *testing.T) {
	t.Parallel()
	g, _ := recordingRig(t)
	mine, theirs := g.session(t, "padmin", nil), g.session(t, "owner", nil)
	const session = "claude-code:fix-login"
	for _, c := range [][2]string{{mine, "MINE"}, {theirs, "TEAMMATE"}} {
		if w := inSession(g.r, c[0], session, http.MethodPut, "/api/projects/alpha/services/web/env-vars/"+c[1], `{"value":"v"}`); w.Code >= 300 {
			t.Fatalf("%s: %d %s", c[1], w.Code, w.Body)
		}
		time.Sleep(5 * time.Millisecond)
	}
	names := func() (out []string) {
		for _, s := range crs[kube.KusoService](t, g, kube.GVRServices) {
			if s.Name == "alpha-web" {
				for _, v := range s.Spec.EnvVars {
					out = append(out, v.Name)
				}
			}
		}
		return out
	}
	w := call(g.r, mine, http.MethodPost, "/api/sessions/"+session+"/undo", "")
	if w.Code != http.StatusOK || !slices.Contains(names(), "TEAMMATE") || !strings.Contains(w.Body.String(), "refused") {
		t.Errorf("undo: %d %s, variables left %v", w.Code, w.Body, names())
	}
	w = call(g.r, theirs, http.MethodPost, "/api/sessions/"+session+"/undo?anyone=1", "")
	if w.Code != http.StatusOK || slices.Contains(names(), "TEAMMATE") || slices.Contains(names(), "MINE") {
		t.Errorf("an admin's undo of everyone's: %d %s, variables left %v", w.Code, w.Body, names())
	}
}
