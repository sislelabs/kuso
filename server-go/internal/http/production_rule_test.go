package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
	"kuso/server/internal/testsh"
)

func TestProductionRule(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	const prodCode = "production_admin_required"
	type req struct {
		who, method, path, body string
		scope                   *auth.TokenScope
		// refused by the production rule; otherwise anything but a 403
		refused bool
	}
	full := &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}
	deploy := &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}}
	qa := &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}
	for _, r := range []req{
		{"editor", "PUT", "services/web/env-vars/A", `{"value":"x"}`, nil, true},
		{"editor", "PUT", "services/web/envs/production/env-vars/A", `{"value":"x"}`, nil, true},
		{"editor", "PUT", "services/web/envs/qa/env-vars/A", `{"value":"x"}`, nil, false},
		{"editor", "POST", "services/web/secrets", `{"key":"A","value":"x"}`, nil, true},
		{"editor", "POST", "services/web/secrets", `{"key":"A","value":"x","env":"qa"}`, nil, false},
		{"editor", "PUT", "services/api/envs/alpha-api-old/env-vars/A", `{"value":"x"}`, nil, true}, // unlabelled
		{"editor", "POST", "services/web/stop", `{}`, nil, true},
		{"editor", "POST", "services/web-staging/stop", `{}`, nil, false},
		{"editor", "POST", "services/web/restart", `{}`, nil, false},
		{"editor", "POST", "services/web/builds", `{"branch":"main"}`, nil, false},
		{"editor", "POST", "services/web/wake", `{}`, nil, false},
		{"editor", "DELETE", "services/web/vulns/ignores/1", ``, nil, true},

		{"editor", "POST", "services/web/envs", `{"name":"uat","branch":"main"}`, nil, false},
		{"editor", "POST", "services/web/envs", `{"name":"uat2","branch":"main","shareAddons":true}`, nil, true},
		{"editor", "POST", "services/web/envs", `{"name":"production","branch":"main"}`, nil, true},
		{"editor", "POST", "env-groups", `{"name":"demo"}`, nil, false},
		{"editor", "POST", "env-groups", `{"name":"demo2","addonPolicy":{"db":"shared"}}`, nil, true},
		{"editor", "PUT", "services/web-staging/subscribed-addons", `{"addons":["db"]}`, nil, true},
		{"editor", "PUT", "services/web-staging/subscribed-addons", `{"addons":["db-lit"]}`, nil, false},
		// ISO7-M1: labelled qa, but production mounts db-used and db-copy
		// holds a restore.
		{"editor", "PUT", "services/web-staging/subscribed-addons", `{"addons":["db-used"]}`, nil, true},
		{"editor", "PUT", "services/web-staging/subscribed-addons", `{"addons":["db-copy"]}`, nil, true},
		{"editor", "PUT", "services/web-staging/subscribed-addons", `{"addons":["db-qa"]}`, nil, false},

		// qa's own addon, and ones that are qa's but production uses, or
		// that live elsewhere.
		{"editor", "POST", "addons/db-qa/backups/run", `{}`, nil, false},
		{"editor", "POST", "addons/db/backups/run", `{}`, nil, true},
		{"editor", "POST", "addons/db-used/restart", `{}`, nil, true},
		{"editor", "POST", "addons/db-lit/restart", `{}`, nil, true},
		{"editor", "POST", "addons/db-copy/restart", `{}`, nil, true},
		{"editor", "POST", "addons/db-ext/restart", `{}`, nil, true},
		{"editor", "POST", "addons/db-qa/backups/restore", `{"key":"alpha/alpha-db/x.sql.gz","into":"db","confirm":"db"}`, nil, true},

		// qa owns db-used and db-lit, which production uses.
		{"editor", "DELETE", "envs/alpha-web-qa", ``, nil, true},
		{"editor", "DELETE", "env-groups/qa?confirm=qa", ``, nil, true},
		{"editor", "DELETE", "env-groups/staging?confirm=staging", ``, nil, false},

		{"editor", "PUT", "services/web/env-vars/A", `{"value":"x"}`, full, true},
		{"editor", "PUT", "services/web/envs/qa/env-vars/A", `{"value":"x"}`, full, false},
		{"editor", "PUT", "services/web/envs/production/image", `{"tag":"t2"}`, deploy, true},
		{"editor", "PUT", "services/web/envs/qa/image", `{"tag":"t2"}`, deploy, false},
		{"editor", "POST", "services/web/builds", `{"branch":"main"}`, deploy, false},
		{"editor", "PUT", "services/web/envs/qa/env-vars/A", `{"value":"x"}`, qa, false},
		{"padmin", "PUT", "services/web/envs/production/image", `{"tag":"t2"}`, deploy, false},

		{"padmin", "PUT", "services/web/env-vars/A", `{"value":"x"}`, nil, false},
		{"owner", "PUT", "services/web/env-vars/A", `{"value":"x"}`, nil, false},
	} {
		g, _ := personRig(t)
		w := call(g.r, g.session(t, r.who, r.scope), r.method, "/api/projects/alpha/"+r.path, r.body)
		if got := strings.Contains(w.Body.String(), prodCode); got != r.refused || (w.Code == http.StatusForbidden) != r.refused {
			t.Errorf("%s %s %s %s (%s): %d %s, want refused=%t", r.who, r.method, r.path, r.body, r.scope, w.Code, w.Body, r.refused)
		}
		if r.refused {
			if wr := g.writes(); len(wr) > 0 {
				t.Errorf("%s %s %s changed the cluster: %v", r.who, r.method, r.path, wr)
			}
			for _, want := range []string{"project admin", "kuso "} {
				if !strings.Contains(w.Body.String(), want) && !strings.Contains(r.body, "share") {
					t.Errorf("%s %s: the refusal doesn't say %q: %s", r.method, r.path, want, w.Body)
				}
			}
		}
	}
}

// The rule follows the role and the setting as they are at each request.
func TestProductionRuleFollowsRoleAndSetting(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	g.iss.SetProductionPolicy(d.EditorsMayEditProduction)
	tok := g.session(t, "editor", nil)
	set := func() int {
		return call(g.r, tok, "PUT", "/api/projects/alpha/services/web/env-vars/A", `{"value":"x"}`).Code
	}
	grant := func(role db.ProjectRole) {
		t.Helper()
		if _, err := d.AddProjectGrant(t.Context(), "alpha", "editor", "", role); err != nil {
			t.Fatal(err)
		}
	}
	if c := set(); c != http.StatusForbidden {
		t.Errorf("editor: %d", c)
	}
	grant(db.ProjectRoleAdmin)
	if c := set(); c != http.StatusOK {
		t.Errorf("made admin: %d", c)
	}
	grant(db.ProjectRoleEditor)
	if c := set(); c != http.StatusForbidden {
		t.Errorf("made editor again: %d", c)
	}
	owner := g.session(t, "owner", nil)
	w := call(g.r, owner, "PUT", "/api/admin/settings/production-access", `{"editorsMayEditProduction":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("setting: %d %s", w.Code, w.Body)
	}
	var got struct {
		EditorsMayEditProduction bool
		Editors                  []db.ProductionEditor
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || !got.EditorsMayEditProduction ||
		!slices.ContainsFunc(got.Editors, func(e db.ProductionEditor) bool {
			return e.UserID == "editor" && slices.Equal(e.Projects, []string{"alpha"})
		}) ||
		slices.ContainsFunc(got.Editors, func(e db.ProductionEditor) bool {
			return e.UserID == "padmin" || e.UserID == "qaeditor" || e.UserID == "viewer"
		}) {
		t.Errorf("setting: %v %s", err, w.Body)
	}
	if c := set(); c != http.StatusOK {
		t.Errorf("setting on: %d", c)
	}
	if w := call(g.r, tok, "GET", "/api/auth/session", ""); !strings.Contains(w.Body.String(), `"editorsMayEditProduction":true`) {
		t.Errorf("session doesn't say: %s", w.Body)
	}
	if c := call(g.r, tok, "PUT", "/api/admin/settings/production-access", `{"editorsMayEditProduction":true}`).Code; c != http.StatusForbidden {
		t.Errorf("an editor changed the setting: %d", c)
	}
	call(g.r, owner, "PUT", "/api/admin/settings/production-access", `{"editorsMayEditProduction":false}`)
	if c := set(); c != http.StatusForbidden {
		t.Errorf("setting off: %d", c)
	}
	g.iss.SetProductionPolicy(func(context.Context) (bool, error) { return true, errors.New("database down") })
	if c := set(); c != http.StatusForbidden {
		t.Errorf("setting unreadable: %d", c)
	}
}

// An editor who is also admin of one environment keeps that, and no more.
func TestProductionRuleForMixedAccess(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	if err := d.CreateGroup(t.Context(), "eds", "eds", ""); err != nil {
		t.Fatal(err)
	}
	if err := d.AddUserToGroup(t.Context(), "stager", "eds"); err != nil {
		t.Fatal(err)
	}
	all := []string{}
	if _, err := d.SetProjectGrant(t.Context(), "alpha", "", "eds", db.ProjectRoleEditor, &all); err != nil {
		t.Fatal(err)
	}
	tok := g.session(t, "stager", nil)
	for _, c := range []struct {
		path string
		want bool
	}{
		{"services/web/envs/production/env-vars/A", false},
		{"services/web/envs/qa/env-vars/A", true},
		{"services/web/envs/staging/env-vars/A", true},
		{"services/web/env-vars/A", false},
	} {
		w := call(g.r, tok, "PUT", "/api/projects/alpha/"+c.path, `{"value":"x"}`)
		if (w.Code < 300) != c.want {
			t.Errorf("%s: %d %s, want allowed=%t", c.path, w.Code, w.Body, c.want)
		}
	}
	// Admin of staging must not carry over into creating environments there.
	if w := call(g.r, tok, "POST", "/api/projects/alpha/services/web/envs", `{"name":"uat","branch":"main","seedFrom":"production"}`); w.Code != http.StatusForbidden {
		t.Errorf("seeded from production: %d %s", w.Code, w.Body)
	}
	if w := call(g.r, tok, "POST", "/api/projects/alpha/services/web/envs", `{"name":"staging","branch":"main","seedFrom":"production"}`); w.Code != http.StatusForbidden {
		t.Errorf("seeded staging from production: %d %s", w.Code, w.Body)
	}
}

// Reverting an image takes production back to a version it ran; any other
// revision is its configuration.
func TestProductionRuleImageRevert(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind, name, snapshot, query string
		refused                     bool
	}{
		{"environment", "web-production", `{"op":"environment.image","service":"web","env":"production","image":{"repository":"r/alpha/web","tag":"t0"}}`, "", false},
		{"environment", "web-production", `{"op":"environment.image","service":"web","env":"production"}`, "?mode=undo", true},
		{"environment", "web-production", `{"op":"environment.vars","service":"web","env":"production"}`, "", true},
		{"service", "web", `{"patch":{"image":{"repository":"r/alpha/web","tag":"t0"}}}`, "?env=production", false},
		{"service", "web", `{"patch":{"image":{"repository":"r/alpha/web","tag":"t0"}}}`, "", true},
		{"service", "web", `{"patch":{"image":{"repository":"r/alpha/web"},"port":9000}}`, "?env=production", true},
		{"service", "web", `{"patch":{"port":9000}}`, "", true},
	} {
		if err := d.InsertRevision(t.Context(), db.Revision{Project: "alpha", Kind: c.kind, Name: c.name, Snapshot: []byte(c.snapshot)}); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := d.QueryRowContext(t.Context(), `SELECT id FROM "Revision" ORDER BY "createdAt" DESC, id LIMIT 1`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		w := call(g.r, g.session(t, "editor", nil), "POST", "/api/projects/alpha/revisions/"+id+"/revert"+c.query, "{}")
		if got := strings.Contains(w.Body.String(), "production_admin_required"); got != c.refused {
			t.Errorf("%s %s %s: %d %s, want refused=%t", c.kind, c.snapshot, c.query, w.Code, w.Body, c.refused)
		}
		if _, err := d.ExecContext(t.Context(), `TRUNCATE "Revision"`); err != nil {
			t.Fatal(err)
		}
	}
}

// The environments of a project may split a host, which would let an editor
// answer for a path of production's.
func TestProductionRuleKeepsProductionHosts(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	for _, c := range []struct {
		method, path, body string
		refused            bool
	}{
		{"POST", "services/web/envs/qa/domains", `{"host":"shop.example.com","path":"/login"}`, true},
		{"PUT", "services/web/envs/qa/domains", `{"hosts":["app.shop.example.com"]}`, true},
		{"POST", "services/web-staging/domains", `{"host":"shop.example.com","path":"/login"}`, true},
		{"POST", "services/web/envs", `{"name":"uat","branch":"main","host":"app.shop.example.com"}`, true},
		{"POST", "services/web/envs/qa/domains", `{"host":"qa.example.com"}`, false},
		{"POST", "services/web-staging/domains", `{"host":"staging.example.com"}`, false},
		{"POST", "services/web/envs", `{"name":"uat","branch":"main","host":"uat.example.com"}`, false},
	} {
		g, _ := personRig(t)
		g.patchCR(t, "env", "alpha-web-production", func(sp map[string]any) {
			sp["additionalHosts"] = []any{"shop.example.com"}
			sp["wildcardDomains"] = []any{map[string]any{"host": "*.shop.example.com", "tlsSecret": "t"}}
		})
		g.patchCR(t, "env", "alpha-web-qa", func(sp map[string]any) { sp["host"] = "web-qa.alpha.example.com" })
		w := call(g.r, g.session(t, "editor", nil), c.method, "/api/projects/alpha/"+c.path, c.body)
		if got := strings.Contains(w.Body.String(), "production_admin_required"); got != c.refused || !got && w.Code >= 300 {
			t.Errorf("%s %s %s: %d %s, want refused=%t", c.method, c.path, c.body, w.Code, w.Body, c.refused)
		}
	}
}
