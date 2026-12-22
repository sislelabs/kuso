package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"

	"kuso/pkg/kusoApi"
)

// A deferred answer ends the process, so the command runs in a child of its
// own.
func TestDeferredAnswerIsJSON(t *testing.T) {
	if url := os.Getenv("KUSO_TEST_DEFERRED"); url != "" {
		args := []string{"service", "delete", "shop", "web", "--yes", "-o", "json"}
		os.Args = append([]string{"kuso"}, args...)
		api = &kusoApi.KusoClient{}
		api.Init(url, "test-token")
		api.OnDeferred = printDeferred
		_, _ = runRoot(t, args...)
		os.Exit(3)
	}
	for want, answer := range map[string]struct {
		status int
		body   string
	}{
		"recycle_bin":    {200, `{"inBin":true,"message":"in the recycle bin"}`},
		"change_request": {202, `{"changeRequest":{"id":"cr1"},"message":"sent to the admins"}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodDelete {
				w.WriteHeader(answer.status)
				_, _ = io.WriteString(w, answer.body)
				return
			}
			_, _ = io.WriteString(w, `{}`)
		}))
		defer srv.Close()
		child := exec.Command(os.Args[0], "-test.run=^TestDeferredAnswerIsJSON$")
		child.Env = append(os.Environ(), "KUSO_TEST_DEFERRED="+srv.URL, "HOME="+t.TempDir())
		out, err := child.Output()
		var got commandResult
		if jerr := json.Unmarshal(out, &got); err != nil || jerr != nil || got.Deferred != want || got.Command != "kuso service delete" || got.Message == "" {
			t.Errorf("%s: err %v, stdout %q (%v)", want, err, out, jerr)
		}
	}
}
