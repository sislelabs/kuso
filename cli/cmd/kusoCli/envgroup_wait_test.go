package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// A big group is created and deleted in the background: the command waits for
// the end and reports that, not the start.
func TestEnvGroupWaitsForTheOperation(t *testing.T) {
	defer func(d time.Duration) { envGroupPoll = d }(envGroupPoll)
	envGroupPoll = time.Millisecond
	running := `{"name":"demo","operation":{"kind":"create","state":"running","done":3,"total":30}}`
	for _, tc := range []struct {
		name string
		args []string
		// gets are the answers to GET, the last one repeated.
		gets    []string
		wantErr string
		wantOut string
	}{
		{"create", []string{"env-group", "create", "shop", "demo"},
			[]string{running, "502", `{"name":"demo","operation":{"kind":"create","state":"succeeded"},"warnings":["web-demo: API still points at x"]}`},
			"", "WARNING"},
		{"failed create", []string{"env-group", "create", "shop", "demo"},
			[]string{running, `{"name":"demo","operation":{"kind":"create","state":"failed","error":"clone env for web failed"}}`},
			"clone env for web failed", ""},
		{"delete", []string{"env-group", "delete", "shop", "demo", "-y"}, []string{running, "404"}, "", "deleted"},
		{"environment create", []string{"environment", "create", "shop", "demo"},
			[]string{running, `{"name":"demo","operation":{"kind":"create","state":"succeeded"}}`}, "", "environment shop/demo created"},
		// The first GET is delete asking whether demo is a whole environment.
		{"environment delete", []string{"environment", "delete", "shop", "demo", "-y"}, []string{running, running, "404"}, "", "environment shop/demo deleted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodGet {
					w.WriteHeader(http.StatusAccepted)
					_, _ = w.Write([]byte(running))
					return
				}
				if r.URL.Path != "/api/projects/shop/env-groups/demo" {
					return
				}
				body := tc.gets[min(n, len(tc.gets)-1)]
				n++
				switch body {
				case "404":
					w.WriteHeader(http.StatusNotFound)
				case "502":
					w.WriteHeader(http.StatusBadGateway)
				default:
					_, _ = w.Write([]byte(body))
				}
			}))
			t.Cleanup(srv.Close)
			api = &kusoApi.KusoClient{}
			api.Init(srv.URL, "test-token")
			t.Cleanup(func() { api = nil; envGroupDeleteYes, environmentDeleteYes = false, false })
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, tc.args...) })
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if !strings.Contains(out, tc.wantOut) {
				t.Errorf("output %q lacks %q", out, tc.wantOut)
			}
		})
	}
}

// A delete the server kept in the recycle bin says so, with how to restore.
func TestEnvGroupDeleteSaysRecycleBin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodDelete {
			_, _ = w.Write([]byte(`{"inBin":true,"message":"envgroup demo is in the recycle bin until later. Restore it with: kuso trash restore shop envgroup/demo"}`))
		}
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil; envGroupDeleteYes = false })
	var err error
	out := captureStdout(t, func() { _, err = runRoot(t, "env-group", "delete", "shop", "demo", "-y") })
	if err != nil || !strings.Contains(out, "kuso trash restore shop envgroup/demo") || strings.Contains(out, "deleted") {
		t.Errorf("err %v, output %q: want the recycle bin message", err, out)
	}
}
