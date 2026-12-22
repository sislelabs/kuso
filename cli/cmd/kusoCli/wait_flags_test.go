package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"kuso/pkg/kusoApi"
)

// Every rollout --wait waits out the deploy check, so each one also takes
// --no-verify to return once the change serves.
func TestEveryWaitTakesNoVerify(t *testing.T) {
	n := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if f := c.Flags().Lookup("wait"); f != nil && f.Usage == rolloutWaitUsage {
			n++
			if c.Flags().Lookup("no-verify") == nil {
				t.Errorf("%s has --wait but no --no-verify", c.CommandPath())
			}
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
	if n == 0 {
		t.Fatal("found no command with --wait")
	}
}

// A wait after a command's own JSON answer printed its progress on the same
// stdout, so nothing could parse it.
func TestWaitKeepsJSONStdout(t *testing.T) {
	file := t.TempDir() + "/kuso.yml"
	if err := os.WriteFile(file, []byte("project: p\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{
		"apply":        {"apply", file, "--yes", "--wait", "-o", "json"},
		"deploy image": {"deploy", "image", "p", "web", "--tag", "v2", "--wait", "-o", "json"},
	} {
		t.Run(name, func(t *testing.T) {
			fakeClock(t)
			polls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method != http.MethodGet:
					_, _ = io.WriteString(w, `{"plan":{},"service":"web","environment":"production","image":"r:v2"}`)
				case strings.HasSuffix(r.URL.Path, "/envs"):
					status := `{"state":"deploying","rolloutPending":"starting"}`
					if polls++; polls > 2 {
						status = `{"state":"running"}`
					}
					_, _ = io.WriteString(w, `[{"metadata":{"name":"p-web-production","labels":{"kuso.sislelabs.com/env":"production"}},"spec":{"service":"p-web","kind":"production"},"status":`+status+`}]`)
				default:
					_, _ = io.WriteString(w, `[]`)
				}
			}))
			defer srv.Close()
			prev := api
			t.Cleanup(func() { api = prev; rolloutWant = nil })
			api = new(kusoApi.KusoClient)
			api.Init(srv.URL, "")
			var err error
			out := captureStdout(t, func() { _, err = runRoot(t, args...) })
			if err != nil {
				t.Fatal(err)
			}
			if polls < 3 {
				t.Errorf("waited for %d polls, want the rollout to finish", polls)
			}
			if !json.Valid([]byte(out)) {
				t.Errorf("stdout is not one JSON document:\n%s", out)
			}
		})
	}
}
