package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/client-go/tools/remotecommand"
	utilexec "k8s.io/client-go/util/exec"

	"kuso/server/internal/auth"
)

func execHTTPRig(t *testing.T, run func(ctx context.Context, opts remotecommand.StreamOptions) error) (post func(claims auth.Claims, body string) (int, ServiceExecResult, string), calls func() []execCall) {
	t.Helper()
	h, iss, calls := execHandler(t, run)
	h.ConsoleEnabled = func() bool { return true }
	r := chi.NewRouter()
	r.Group(func(r chi.Router) {
		r.Use(iss.Middleware())
		h.MountAPI(r)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return func(c auth.Claims, body string) (int, ServiceExecResult, string) {
		tok, err := iss.Sign(c)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/projects/p1/services/web/exec", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var res ServiceExecResult
		_ = json.Unmarshal(raw, &res)
		return resp.StatusCode, res, string(raw)
	}, calls
}

func TestRunExec(t *testing.T) {
	post, calls := execHTTPRig(t, func(_ context.Context, o remotecommand.StreamOptions) error {
		if o.Stdin != nil {
			return errors.New("stdin attached")
		}
		_, _ = io.WriteString(o.Stdout, "out")
		_, _ = io.WriteString(o.Stderr, "err")
		return utilexec.CodeExitError{Err: errors.New("command terminated"), Code: 3}
	})
	code, res, raw := post(execAdmin, `{"command":["sh","-c","exit 3"],"container":"sidecar"}`)
	if code != 200 || res.ExitCode == nil || *res.ExitCode != 3 || res.Stdout != "out" || res.Stderr != "err" || res.Container != "sidecar" {
		t.Fatalf("%d %s", code, raw)
	}
	if got := calls(); len(got) != 1 || got[0].pod != "web-1" || got[0].container != "sidecar" || strings.Join(got[0].req.Command, " ") != "sh -c exit 3" {
		t.Errorf("ran %+v", got)
	}
	for _, tc := range []struct {
		name   string
		claims auth.Claims
		body   string
		want   int
	}{
		{"not an admin", auth.Claims{UserID: "u"}, `{"command":["ls"]}`, 403},
		{"qa token on production", scopedExecAdmin(auth.TokenScope{Access: auth.AccessFull, Environments: []string{"qa"}}), `{"command":["ls"]}`, 403},
		{"no command", execAdmin, `{"command":[]}`, 400},
		{"timeout past the cap", execAdmin, `{"command":["ls"],"timeoutSeconds":601}`, 400},
		{"unknown container", execAdmin, `{"command":["ls"],"container":"nope"}`, 400},
	} {
		if code, _, raw := post(tc.claims, tc.body); code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, code, raw, tc.want)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("a refused call ran %+v", got)
	}
}

func TestRunExecConsoleSwitch(t *testing.T) {
	h, iss, calls := execHandler(t, func(context.Context, remotecommand.StreamOptions) error { return nil })
	tok, _ := iss.Sign(execAdmin)
	for name, hook := range map[string]func() bool{"disabled": func() bool { return false }, "not wired": nil} {
		h.ConsoleEnabled = hook
		r := chi.NewRouter()
		r.Group(func(r chi.Router) {
			r.Use(iss.Middleware())
			h.MountAPI(r)
		})
		req := httptest.NewRequest(http.MethodPost, "/api/projects/p1/services/web/exec", strings.NewReader(`{"command":["ls"]}`))
		req.Header.Set("Authorization", "Bearer "+tok)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if got := calls(); len(got) != 0 {
		t.Errorf("ran %+v", got)
	}
}

func TestRunExecTimeout(t *testing.T) {
	post, _ := execHTTPRig(t, func(ctx context.Context, o remotecommand.StreamOptions) error {
		_, _ = io.WriteString(o.Stdout, "partial")
		<-ctx.Done()
		return ctx.Err()
	})
	code, res, raw := post(execAdmin, `{"command":["sleep","100"],"timeoutSeconds":1}`)
	if code != 200 || res.ExitCode != nil || !strings.Contains(res.Error, "stopped after 1s") || res.Stdout != "partial" {
		t.Errorf("%d %s", code, raw)
	}
}
