package handlers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/tools/remotecommand"
)

// A disabled shell switch, or none wired at all, refuses every route that
// runs a process in a pod, before anything runs.
func TestShellSwitchRefuses(t *testing.T) {
	t.Parallel()
	for name, hook := range map[string]func() bool{"disabled": func() bool { return false }, "not wired": nil} {
		h, iss, calls := execHandler(t, func(context.Context, remotecommand.StreamOptions) error { return nil })
		h.ShellAllowed = hook
		tok, _ := iss.Sign(execAdmin)
		r := chi.NewRouter()
		h.Mount(r)
		r.Group(func(r chi.Router) {
			r.Use(iss.Middleware())
			h.MountAPI(r)
		})
		for _, c := range []struct{ method, path string }{
			{http.MethodGet, "/ws/projects/p1/services/web/terminal"},
			{http.MethodGet, "/ws/projects/p1/services/web/exec"},
			{http.MethodPost, "/api/projects/p1/services/web/exec"},
		} {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(`{"command":["ls"]}`))
			req.Header.Set("Authorization", "Bearer "+tok)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "KUSO_SHELL_DISABLED") {
				t.Errorf("%s %s: %d %s", name, c.path, w.Code, w.Body)
			}
		}
		ran := false
		sb := sandboxExecRouterWith(t, func(context.Context, string, string, []string, io.Reader, io.Writer, io.Writer) error {
			ran = true
			return nil
		}, hook)
		if code, _ := execSandbox(t, sb, `{"command":["ls"]}`); code != http.StatusForbidden {
			t.Errorf("%s sandbox exec: %d", name, code)
		}
		if got := calls(); len(got) != 0 || ran {
			t.Errorf("%s: ran %+v sandbox=%v", name, got, ran)
		}
	}
}
