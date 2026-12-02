package http

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"kuso/server/internal/auth"
)

// A fix is open to every token in the scope table because it is only the
// API call it stands for, made through the router with the same token. So
// that call must be refused exactly as it would be made by hand, and a dry
// run must change nothing.
func TestFixIsJudgedAsTheCallItMakes(t *testing.T) {
	g := newEnvScopeRig(t)
	const path = "/api/projects/alpha/fixes/restart"

	read := g.token(t, auth.TokenScope{Access: auth.AccessRead, Projects: []string{"alpha"}})
	w := call(g.r, read, http.MethodPost, path, `{"target":"web","dryRun":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("dry run with a read token: %d %s", w.Code, w.Body)
	}
	var plan struct {
		Plan string `json:"plan"`
		Call struct{ Method, Path string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &plan); err != nil || plan.Call.Path != "/api/projects/alpha/services/web/restart" || !strings.Contains(plan.Plan, "web (production)") {
		t.Fatalf("dry run = %s (%v)", w.Body, err)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a dry run changed %v", writes)
	}
	w = call(g.r, read, http.MethodPost, path, `{"target":"web"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "API token's scope") {
		t.Fatalf("restart with a read token: %d %s", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a refused fix changed %v", writes)
	}

	other := g.token(t, auth.TokenScope{Access: auth.AccessFull, Projects: []string{"beta"}})
	if w := call(g.r, other, http.MethodPost, path, `{"target":"web","dryRun":true}`); w.Code != http.StatusForbidden {
		t.Fatalf("another project's token: %d %s", w.Code, w.Body)
	}

	staging := g.token(t, auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa", "staging"}})
	w = call(g.r, staging, http.MethodPost, path, `{"target":"web","env":"production"}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("an env-limited token restarted production: %d %s", w.Code, w.Body)
	}
	if writes := g.writes(); len(writes) != 0 {
		t.Fatalf("a refused fix changed %v", writes)
	}
}
