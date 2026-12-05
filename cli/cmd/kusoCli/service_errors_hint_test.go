package kusoCli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// S8: an app that returns 500 with the error only in the body logs
// nothing, so `service errors` is empty; it must point at `kuso requests`.
func TestServiceErrorsEmptyPointsAtRecent5xx(t *testing.T) {
	for _, tc := range []struct {
		requests string
		want     bool
	}{
		{`{"requests":[{"ts":"2026-12-01T10:00:00Z","method":"GET","path":"/api/todos","status":500}]}`, true},
		{`{"requests":[]}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/services/api/errors"):
				_, _ = io.WriteString(w, "[]")
			case strings.HasSuffix(r.URL.Path, "/services/api/requests") && r.URL.Query().Get("status") == "5xx":
				_, _ = io.WriteString(w, tc.requests)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		api = &kusoApi.KusoClient{}
		api.Init(srv.URL, "test-token")
		out := captureStdout(t, func() {
			if _, err := runRoot(t, "service", "errors", "shop", "api"); err != nil {
				t.Error(err)
			}
		})
		srv.Close()
		api = nil
		got := strings.Contains(out, "answered 500 to GET /api/todos") && strings.Contains(out, "kuso requests shop api --status 5xx")
		if got != tc.want {
			t.Errorf("requests %s: hint=%v, want %v:\n%s", tc.requests, got, tc.want, out)
		}
	}
}
