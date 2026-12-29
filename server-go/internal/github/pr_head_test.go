package github

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GitHub redelivers an old pull_request event: the preview stays on the
// newest commit. An API answer older than the delivery changes nothing.
func TestPullRequest_BuildsTheCurrentHead(t *testing.T) {
	t.Parallel()
	head, updated, status := strings.Repeat("b", 40), "2026-12-01T10:00:00Z", http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"t","expires_at":"2099-01-01T00:00:00Z"}`))
		case strings.HasSuffix(r.URL.Path, "/repos/example/alpha/pulls/9"):
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"number":9,"state":"open","updated_at":%q,"head":{"sha":%q}}`, updated, head)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	for _, c := range []struct {
		name, updated string
		status        int
		want          string
	}{
		{"old delivery", "2026-12-01T10:00:00Z", 200, "b"},
		{"API behind the delivery", "2026-12-01T08:00:00Z", 200, "a"},
		{"API down", "2026-12-01T10:00:00Z", 502, "a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			updated, status = c.updated, c.status
			d := newDispatcher(t, seedProj("alpha", "https://github.com/example/alpha", "main", true, 5), seedSvc("alpha", "web"))
			d.Client = testClient(t, srv.URL)
			body := strings.ReplaceAll(string(prBodyAt(t, "synchronize", 9, "2026-12-01T09:00:00Z", "")), sha40, strings.Repeat("a", 40))
			body = strings.Replace(body, "{", `{"installation":{"id":5},`, 1)
			if err := d.Dispatch(context.Background(), "pull_request", []byte(body)); err != nil {
				t.Fatal(err)
			}
			bs, err := d.Builds.List(context.Background(), "alpha", "web")
			if err != nil || len(bs) != 1 {
				t.Fatalf("builds = %+v, %v", bs, err)
			}
			if got := bs[0].Spec.Ref; got != strings.Repeat(c.want, 40) {
				t.Errorf("built %s, want %s...", got, c.want)
			}
		})
	}
}
