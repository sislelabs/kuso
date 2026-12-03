package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// rollback and run return before anything serves or finishes; each says
// what to run to find out.
func TestReturnEarlyCommandsPrintTheWaitCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"metadata":{"name":"r1"}}`)
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })
	orig := os.Stderr
	t.Cleanup(func() { os.Stderr = orig })
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"build", "rollback", "shop", "api", "b1", "--yes"}, "kuso rollout wait shop api\n"},
		{[]string{"run", "shop", "api", "--", "migrate"}, "kuso run list shop api (or pass -f"},
	} {
		var err error
		out := captureStdout(t, func() {
			os.Stderr = os.Stdout
			_, err = runRoot(t, c.args...)
			os.Stderr = orig
		})
		if err != nil || !strings.Contains(out, c.want) {
			t.Errorf("kuso %s: err %v, output %q lacks %q", strings.Join(c.args, " "), err, out, c.want)
		}
	}
}
