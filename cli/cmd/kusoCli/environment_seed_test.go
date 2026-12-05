package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"kuso/pkg/kusoApi"
)

// r9h A9H-2: `environment add --seed-from` says the copy runs in the
// background, and --wait blocks until it lands, failing when it failed.
func TestEnvironmentAddSeedFrom(t *testing.T) {
	defer func(s func(time.Duration)) { pollSleep = s }(pollSleep)
	pollSleep = func(time.Duration) {}
	running := `{"name":"staging","seeds":[{"addon":"db-staging","state":"running"}]}`
	for _, tc := range []struct {
		name    string
		wait    bool
		gets    []string
		wantErr string
		wantOut []string
	}{
		{"no wait", false, []string{running}, "", []string{"copying production's data into db-staging in the background", "kuso environment get shop staging"}},
		{"wait landed", true, []string{running, running, `{"seeds":[{"addon":"db-staging","state":"succeeded"}]}`}, "", []string{"db-staging: data copied"}},
		{"wait failed", true, []string{running, `{"seeds":[{"addon":"db-staging","state":"failed","reason":"seed job did not complete"}]}`},
			"the data copy into db-staging failed", []string{"the data copy failed: seed job did not complete"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodPost:
					_, _ = w.Write([]byte(`{"spec":{"host":"web-staging.shop.example.com"}}`))
				case r.URL.Path == "/api/projects/shop/env-groups/staging":
					_, _ = w.Write([]byte(tc.gets[min(n, len(tc.gets)-1)]))
					n++
				}
			}))
			t.Cleanup(srv.Close)
			api = &kusoApi.KusoClient{}
			api.Init(srv.URL, "test-token")
			t.Cleanup(func() { api = nil; environmentAddSeedFrom, environmentAddWait = "", false })
			args := []string{"environment", "add", "shop", "web", "staging", "--branch", "main", "--seed-from", "production"}
			if tc.wait {
				args = append(args, "--wait")
			}
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, args...) })
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			for _, want := range tc.wantOut {
				if !strings.Contains(out, want) {
					t.Errorf("output %q lacks %q", out, want)
				}
			}
		})
	}
}
