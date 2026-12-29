package http

import (
	"net/http"
	"testing"
	"time"

	"kuso/server/internal/db"
)

// Naming something that isn't there is a 4xx, not a success.
func TestMissingTargetsAreRefused(t *testing.T) {
	t.Parallel()
	g, d, _ := binRig(t)
	if _, err := d.ExecContext(t.Context(), `TRUNCATE "ErrorEvent", "Revision"`); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordErrors(t.Context(), []db.ErrorEvent{{Project: "alpha", Service: "alpha-web", Env: "production", Pod: "p", Fingerprint: "065dc963", Message: "m", RawLine: "m", Ts: time.Now(), Count: 1},
		{Project: "alpha", Service: "alpha-web-staging", Env: "staging", Pod: "p", Fingerprint: "5ta91", Message: "m", RawLine: "m", Ts: time.Now(), Count: 1}}, nil); err != nil {
		t.Fatal(err)
	}
	owner := g.session(t, "owner", nil)
	const web = "/api/projects/alpha/services/web"
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, web + "/errors/nope/resolve", "", http.StatusNotFound},
		{http.MethodPost, web + "/errors/065dc963/resolve", "", http.StatusOK},
		{http.MethodDelete, web + "/errors/065dc963/resolve", "", http.StatusNoContent},
		{http.MethodPost, web + "/errors/5ta91/resolve", "", http.StatusNotFound},
		{http.MethodPost, web + "/errors/5ta91/resolve?env=staging", "", http.StatusOK},
		{http.MethodGet, "/api/projects/alpha/revisions/service/nope", "", http.StatusNotFound},
		{http.MethodGet, "/api/projects/alpha/revisions/addon/nope", "", http.StatusNotFound},
		{http.MethodGet, "/api/projects/alpha/revisions/service/web", "", http.StatusOK},
		{http.MethodGet, "/api/projects/alpha/revisions/environment/web-qa", "", http.StatusOK},
		{http.MethodPost, web + "/secrets", `{"key":"MY KEY","value":"v"}`, http.StatusBadRequest},
		{http.MethodPut, "/api/projects/alpha/shared-secrets", `{"key":"MY KEY","value":"v"}`, http.StatusBadRequest},
	} {
		if _, w := g.do(owner, c.method, c.path, c.body); w.Code != c.want {
			t.Errorf("%s %s: %d %s, want %d", c.method, c.path, w.Code, w.Body, c.want)
		}
	}
}
