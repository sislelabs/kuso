package http

import (
	"net/http"
	"strings"
	"testing"
)

// ISO-R6-1: reading one key of an addon's Secret through a variable is
// subscribing to the addon, so an editor gets the same refusal for an addon
// production uses, the project's own or an external one, on every
// environment, unless the environment already reads it.
func TestProductionRuleAddonRefs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		who, path, body string
		refused         bool
	}{
		// web-staging only runs in staging, which shares production's db.
		{"editor", "services/web-staging/env-vars/DATABASE_URL", `{"value":"${{ db.PROD_URL }}"}`, true},
		{"editor", "services/web-staging/env-vars/DEV_URL", `{"value":"${{ db-dev.DEV_URL }}"}`, true},
		{"editor", "services/web/envs/qa/env-vars/EXT_URL", `{"value":"${{ db-ext.URL }}"}`, true},
		{"editor", "services/web/envs/qa/env-vars/QA_URL", `{"value":"${{ db-qa.QA_URL }}"}`, false},
		// Its environment mounts db-lit already.
		{"editor", "services/web-staging/env-vars/LIT_URL", `{"value":"${{ db-lit.URL }}"}`, false},
		{"padmin", "services/web-staging/env-vars/DATABASE_URL", `{"value":"${{ db.PROD_URL }}"}`, false},
	} {
		g, _ := personRig(t)
		w := call(g.r, g.session(t, c.who, nil), "PUT", "/api/projects/alpha/"+c.path, c.body)
		if got := strings.Contains(w.Body.String(), "production_admin_required"); got != c.refused || got && w.Code != http.StatusForbidden {
			t.Errorf("%s PUT %s %s: %d %s, want refused=%t", c.who, c.path, c.body, w.Code, w.Body, c.refused)
		}
		if !c.refused {
			continue
		}
		if wr := g.writes(); len(wr) > 0 {
			t.Errorf("%s PUT %s: refused, but changed the cluster: %v", c.who, c.path, wr)
		}
	}
}
