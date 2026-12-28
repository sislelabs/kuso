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

// An env-limited caller is told the bin holds items they can't see.
func TestTrashList_SaysWhatIsHidden(t *testing.T) {
	for _, body := range []string{`[]`, `[{"id":"i1","kind":"service","project":"shop","name":"web","purgeAt":"2099-01-01T00:00:00Z"}]`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Kuso-Hidden", "2")
			_, _ = w.Write([]byte(body))
		}))
		api = &kusoApi.KusoClient{}
		api.Init(srv.URL, "test-token")
		out := captureStdout(t, func() {
			if _, err := runRoot(t, "trash", "list", "shop"); err != nil {
				t.Fatal(err)
			}
		})
		srv.Close()
		api = nil
		if !strings.Contains(out, "2 more item(s) in environments you can't see") || strings.Contains(out, "is empty") {
			t.Errorf("body %s:\n%s", body, out)
		}
	}
}

func TestTrashData(t *testing.T) {
	for want, it := range map[string]kusoApi.TrashItem{
		"yes":                      {Kind: "service", PurgeData: true, Environments: []string{"staging"}},
		"no":                       {Kind: "service"},
		"only staging's databases": {Kind: "service", Environments: []string{"staging"}},
		"its own databases":        {Kind: "envgroup"},
	} {
		if got := trashData(it); got != want {
			t.Errorf("%+v = %q, want %q", it, got, want)
		}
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
