package http

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/auth"
	"kuso/server/internal/db"
)

// Who may tunnel to which addon, and read the credentials for it. Past the
// check the tunnel fails with a 503: the rig has no Services.
func TestAddonTunnelAccess(t *testing.T) {
	t.Parallel()
	g, d := personRig(t)
	toks := map[string]string{
		"deploy token":  g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessDeploy, Projects: []string{"alpha"}}),
		"read token":    g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessRead}),
		"full token":    g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"alpha"}}),
		"other project": g.session(t, "padmin", &auth.TokenScope{Access: auth.AccessFull, Projects: []string{"beta"}}),
		"qa token":      g.session(t, "owner", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}),
		"editor qa tok": g.session(t, "editor", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}),
		"stg token":     g.session(t, "owner", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"staging"}}),
	}
	for _, u := range []string{"owner", "padmin", "editor", "viewer", "member", "qaeditor", "stager", "former"} {
		toks[u] = g.session(t, u, nil)
	}
	all := []string{"db", "db-qa", "db-used", "db-ext", "db-inst", "db-dev", "db-lit", "db-copy", "db-cron"}
	allowed := map[string][]string{
		"owner": all, "padmin": all, "full token": all,
		"editor":   {"db-qa"},
		"member":   {"db-qa"},
		"qaeditor": {"db-qa"},
		"qa token": {"db-qa"},
		// The token is limited to qa, the owner is an editor.
		"editor qa tok": {"db-qa"},
	}
	for who, tok := range toks {
		for _, a := range all {
			want := slices.Contains(allowed[who], a)
			if w := call(g.r, tok, http.MethodGet, "/ws/projects/alpha/addons/"+a+"/portforward", ""); (w.Code != http.StatusForbidden) != want {
				t.Errorf("%s tunnel to %s: %d %s", who, a, w.Code, w.Body)
			} else if want && w.Code != http.StatusServiceUnavailable {
				t.Errorf("%s tunnel to %s: %d %s", who, a, w.Code, w.Body)
			}
			if w := call(g.r, tok, http.MethodGet, "/api/projects/alpha/addons/"+a+"/secret", ""); (w.Code != http.StatusForbidden) != want {
				t.Errorf("%s secret of %s: %d %s", who, a, w.Code, w.Body)
			}
		}
		// The shared instance servers, and another project's name.
		for _, p := range []string{"/ws/projects/kuso-instance/addons/pg/portforward", "/ws/projects/beta/addons/alpha-db-qa/portforward"} {
			if w := call(g.r, tok, http.MethodGet, p, ""); (w.Code == http.StatusForbidden) == (who == "owner") {
				t.Errorf("%s %s: %d %s", who, p, w.Code, w.Body)
			}
		}
	}
	// Someone who could, until the grant was narrowed.
	if _, err := d.SetProjectGrant(t.Context(), "alpha", "editor", "", db.ProjectRoleEditor, &[]string{"staging"}); err != nil {
		t.Fatal(err)
	}
	if w := call(g.r, toks["editor"], http.MethodGet, "/ws/projects/alpha/addons/db-qa/portforward", ""); w.Code != http.StatusForbidden {
		t.Errorf("after narrowing: %d %s", w.Code, w.Body)
	}
}

// What `kuso dev` gets: everything for a project admin, what is the
// environment's own for a caller limited to it, the connection values of
// non-production addons for an editor. The rest is named and withheld.
func TestResolvedEnvAccess(t *testing.T) {
	t.Parallel()
	g, _ := personRig(t)
	get := func(tok, env string) (int, map[string]string, []string, map[string]bool) {
		t.Helper()
		w := call(g.r, tok, http.MethodGet, svcPath+"web/envs/"+env+"/resolved", "")
		var out struct {
			Vars     []struct{ Name, Value string }
			Withheld []string
			Addons   []struct {
				Name   string
				Tunnel bool
			}
		}
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		vals, tunnels := map[string]string{}, map[string]bool{}
		for _, v := range out.Vars {
			vals[v.Name] = v.Value
		}
		for _, a := range out.Addons {
			tunnels[a.Name] = a.Tunnel
		}
		return w.Code, vals, out.Withheld, tunnels
	}
	own := []string{"OWN", "QA_KEY", "QA_URL"}
	foreign := []string{"INHERITED", "MIXED", "PROD_URL", "SERVICE_KEY", "SHARED"}
	everything := slices.Concat(own, foreign)
	for who, want := range map[string][]string{
		"padmin": everything, "member": own, "editor": {"QA_URL"}, "qaeditor": {"QA_URL"},
	} {
		code, vals, withheld, tunnels := get(g.session(t, who, nil), "qa")
		if code != http.StatusOK {
			t.Errorf("%s: %d", who, code)
			continue
		}
		for _, n := range everything {
			_, got := vals[n]
			if may := slices.Contains(want, n); got != may || slices.Contains(withheld, n) == may {
				t.Errorf("%s: %s readable=%v withheld=%v, want readable=%v", who, n, got, slices.Contains(withheld, n), may)
			}
		}
		if who != "padmin" && (tunnels["db"] || tunnels["db-used"] || tunnels["db-lit"] || tunnels["db-copy"] || !tunnels["db-qa"]) {
			t.Errorf("%s: tunnels %v", who, tunnels)
		}
	}
	_, vals, _, _ := get(g.session(t, "padmin", nil), "qa")
	if vals["MIXED"] != "x-prod-literal" || vals["SHARED"] != "shared-secret" {
		t.Errorf("admin values: %v", vals)
	}
	for who, tok := range map[string]string{
		"editor": g.session(t, "editor", nil), "viewer": g.session(t, "viewer", nil), "member": g.session(t, "member", nil),
		"qa token": g.session(t, "owner", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}),
	} {
		if code, _, _, _ := get(tok, "production"); code != http.StatusForbidden {
			t.Errorf("%s reads production: %d", who, code)
		}
	}
	if code, vals, _, _ := get(g.session(t, "owner", &auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), "qa"); code != 200 || vals["QA_URL"] == "" || vals["PROD_URL"] != "" || vals["SERVICE_KEY"] != "" {
		t.Errorf("qa token: %d %v", code, vals)
	}
	for _, s := range []*auth.TokenScope{{Access: auth.AccessRead}, {Access: auth.AccessDeploy}} {
		if code, _, _, _ := get(g.session(t, "padmin", s), "qa"); code != http.StatusForbidden {
			t.Errorf("%s: %d", s, code)
		}
	}
	if code, _, _, _ := get(g.session(t, "viewer", nil), "qa"); code != http.StatusForbidden {
		t.Errorf("viewer: %d", code)
	}
	if w := call(g.r, g.session(t, "member", nil), http.MethodGet, svcPath+"web/envs/qa/resolved", ""); strings.Contains(w.Body.String(), "prod-") || strings.Contains(w.Body.String(), "shared-secret") {
		t.Errorf("a withheld value is in the answer: %s", w.Body)
	}
}
