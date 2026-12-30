package gitforge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// One linear history a < b < c on each host; "x" is on no line.
func TestIsAncestor(t *testing.T) {
	const a, b, c, x = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddddddddddddd"
	line := []string{a, b, c}
	at := func(sha string) int {
		for i, s := range line {
			if strings.HasPrefix(s, sha) {
				return i
			}
		}
		return -1
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.EscapedPath()
		switch {
		case p == "/api/v4/projects/group%2Fapp/repository/merge_base":
			if r.Header.Get("PRIVATE-TOKEN") != "tok" {
				w.WriteHeader(401)
				return
			}
			refs := r.URL.Query()["refs[]"]
			i, j := at(refs[0]), at(refs[1])
			if i < 0 || j < 0 {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"id": line[min(i, j)]})
		case p == "/api/v1/repos/team/app/commits":
			if r.Header.Get("Authorization") != "token tok" {
				w.WriteHeader(401)
				return
			}
			w.Header().Set("X-HasMore", "false")
			var out []map[string]string
			for i := at(r.URL.Query().Get("sha")); i >= 0; i-- {
				out = append(out, map[string]string{"sha": line[i]})
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.HasPrefix(p, "/repos/octo/app/compare/"):
			base, head, _ := strings.Cut(strings.TrimPrefix(p, "/repos/octo/app/compare/"), "...")
			status := "diverged"
			if i, j := at(base), at(head); i >= 0 && j >= i {
				status = "ahead"
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"status": status})
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "true")
	prevClient, prevAPI := httpClient, githubAPI
	httpClient, githubAPI = srv.Client(), srv.URL
	t.Cleanup(func() { httpClient, githubAPI = prevClient, prevAPI })

	for _, repo := range []struct{ name, url, provider string }{
		{"GitLab", srv.URL + "/group/app.git", "gitlab"},
		{"Gitea", srv.URL + "/team/app.git", ""},
		{"GitLab on a host that doesn't say so", srv.URL + "/group/app.git", ""},
		{"GitHub", "https://github.com/octo/app", ""},
	} {
		for _, tc := range []struct {
			ancestor, descendant string
			want                 bool
		}{{a, c, true}, {b, c[:12], true}, {c, c[:12], true}, {c, a, false}, {x, c, false}} {
			got, err := IsAncestor(context.Background(), repo.url, repo.provider, "tok", tc.ancestor, tc.descendant)
			if got != tc.want || (tc.want && err != nil) {
				t.Errorf("%s: IsAncestor(%s, %s) = %v, %v; want %v", repo.name, tc.ancestor[:4], tc.descendant[:4], got, err, tc.want)
			}
		}
	}
	if on, err := IsAncestor(context.Background(), "https://bitbucket.org/team/app", "", "tok", a, c); on || err == nil {
		t.Errorf("Bitbucket: %v, %v; want an error", on, err)
	}
}
