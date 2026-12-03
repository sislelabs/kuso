package kusoCli

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// DELETED BY shows the username the server resolved, not the user id.
func TestTrashList_ShowsUsername(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"id":"i1","kind":"service","project":"shop","name":"web","deletedBy":"cm9a1b2c3","deletedByName":"alice","purgeAt":"2099-01-01T00:00:00Z"},
			{"id":"i2","kind":"addon","project":"shop","name":"db","deletedBy":"cmgone","purgeAt":"2099-01-01T00:00:00Z"}]`))
	}))
	t.Cleanup(srv.Close)
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "test-token")
	t.Cleanup(func() { api = nil })

	out := captureStdout(t, func() {
		if _, err := runRoot(t, "trash", "list", "shop"); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "alice") || strings.Contains(out, "cm9a1b2c3") || !strings.Contains(out, "cmgone") {
		t.Errorf("table:\n%s", out)
	}
}

// WHAT reads "environment web · staging", not the CR name or envgroup/<name>.
func TestTrashWhat(t *testing.T) {
	for _, c := range []struct {
		it   kusoApi.TrashItem
		want string
	}{
		{kusoApi.TrashItem{Kind: "environment", Name: "p-web-staging-production", Label: "web · staging"}, "environment web · staging"},
		{kusoApi.TrashItem{Kind: "envgroup", Name: "staging"}, "environment staging (every service)"},
		{kusoApi.TrashItem{Kind: "addon", Name: "db"}, "addon/db"},
	} {
		if got := trashWhat(c.it); got != c.want {
			t.Errorf("trashWhat(%+v) = %q, want %q", c.it, got, c.want)
		}
	}
}
