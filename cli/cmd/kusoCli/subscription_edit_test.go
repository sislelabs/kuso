package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"kuso/pkg/kusoApi"
)

func useServer(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	prev := api
	t.Cleanup(func() { api = prev })
	api = new(kusoApi.KusoClient)
	api.Init(srv.URL, "tok")
}

// Somebody else subscribes the service to "cache" between the read and the
// first write.
func TestSubscriptionEdits_KeepAConcurrentChange(t *testing.T) {
	for _, tc := range []struct {
		args []string
		key  string
		want []string
	}{
		{[]string{"project", "addon", "subscribe", "shop", "api", "db"}, "addons", []string{"cache", "db", "old"}},
		{[]string{"project", "addon", "unsubscribe", "shop", "api", "old"}, "addons", []string{"cache"}},
		{[]string{"env", "share", "shop", "api", "db"}, "keys", []string{"cache", "db", "old"}},
		{[]string{"env", "unshare", "shop", "api", "old"}, "keys", []string{"cache"}},
	} {
		stored, writes := []string{"old"}, 0
		useServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				_ = json.NewEncoder(w).Encode(map[string]any{"subscribed": stored, "available": []string{"cache", "db", "old"},
					"sources": []map[string]any{{"keys": []string{"cache", "db", "old"}}}})
				return
			}
			if writes++; writes == 1 {
				stored = append(stored, "cache")
			}
			var body map[string][]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if exp, sent := body["expected"]; sent && !slices.Equal(exp, stored) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			stored = body[tc.key]
			_, _ = w.Write([]byte("{}"))
		})
		if _, err := runRoot(t, tc.args...); err != nil {
			t.Errorf("%v: %v", tc.args, err)
		}
		if got := slices.Sorted(slices.Values(stored)); !slices.Equal(got, tc.want) {
			t.Errorf("%v left %v, want %v", tc.args, got, tc.want)
		}
	}
}
