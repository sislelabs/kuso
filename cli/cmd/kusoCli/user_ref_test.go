package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"kuso/pkg/kusoApi"
)

// Every command that names a user takes the username `user list` shows, as
// `user access` and `grant add` do (AG-9: `user delete <username>` was a 404).
func TestUserCommandsTakeAUsername(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/users" {
			_, _ = w.Write([]byte(`[{"id":"u-123","username":"ana"}]`))
			return
		}
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`{"data":[{"id":"u-123"}]}`))
			return
		}
		mu.Lock()
		got = append(got, r.Method+" "+r.URL.Path)
		mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"user", "delete", "ana", "--yes"}, "DELETE /api/users/id/u-123"},
		{[]string{"user", "role", "ana", "--role", "editor"}, "PUT /api/users/u-123/instance-role"},
		{[]string{"user", "set-password", "ana", "--password", "x"}, "PUT /api/users/id/u-123/password"},
		{[]string{"group", "member", "add", "g1", "ana"}, "POST /api/groups/g1/members/u-123"},
		{[]string{"group", "member", "rm", "g1", "ana", "--yes"}, "DELETE /api/groups/g1/members/u-123"},
		{[]string{"user", "delete", "u-123", "--yes"}, "DELETE /api/users/id/u-123"},
	} {
		mu.Lock()
		got = nil
		mu.Unlock()
		if out, err := runRoot(t, tc.args...); err != nil {
			t.Errorf("%v: %v %s", tc.args, err, out)
			continue
		}
		mu.Lock()
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%v: sent %v, want %s", tc.args, got, tc.want)
		}
		mu.Unlock()
	}
}
