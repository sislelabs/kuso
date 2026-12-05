package kusoCli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestDBSQLHintsAndStdin(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/projects/shop/addons":
			_, _ = w.Write([]byte(`[{"metadata":{"name":"shop-db"}},{"metadata":{"name":"shop-cache"}}]`))
		case strings.HasPrefix(r.URL.Path, "/api/projects/shop/addons/nope/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"addon not found"}`))
		case r.URL.Path == "/api/projects/shop/addons/db/sql/query":
			var req kusoApi.SQLQueryRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			gotQuery = req.Query
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"error":"pq: cannot execute INSERT in a read-only transaction (25006)"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	oldAPI, oldStdin := api, sqlStdin
	defer func() { api, sqlStdin = oldAPI, oldStdin }()
	api = &kusoApi.KusoClient{}
	api.Init(srv.URL, "t")

	_, err := runRoot(t, "db", "sql", "shop", "nope", "SELECT 1")
	if err == nil || !strings.Contains(err.Error(), "addons in shop: db, cache") {
		t.Errorf("missing addon: %v", err)
	}

	sqlStdin = io.NopCloser(strings.NewReader("INSERT INTO t VALUES (1)"))
	_, err = runRoot(t, "db", "sql", "shop", "db", "-")
	if gotQuery != "INSERT INTO t VALUES (1)" {
		t.Errorf("query sent = %q, want the one on stdin", gotQuery)
	}
	if err == nil || !strings.Contains(err.Error(), "kuso db connect shop db") {
		t.Errorf("read-only write: %v", err)
	}
}
