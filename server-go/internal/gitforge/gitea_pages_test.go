package gitforge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

// Gitea caps every page at MAX_RESPONSE_ITEMS, whatever limit= asks for. A
// list cut short there says a changed service is unchanged.
func TestGiteaChangedFiles_ServerWithSmallerPages(t *testing.T) {
	const perPage, total = 30, 60
	for _, header := range []bool{true, false} {
		requests := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests++
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			out := []map[string]string{}
			for i := (page - 1) * perPage; i < min(page*perPage, total); i++ {
				out = append(out, map[string]string{"filename": "f" + strconv.Itoa(i)})
			}
			if header {
				w.Header().Set("X-HasMore", strconv.FormatBool(page*perPage < total))
			}
			_ = json.NewEncoder(w).Encode(out)
		}))
		old := httpClient
		httpClient = srv.Client()
		ch := (&Gitea{root: srv.URL, owner: "o", repo: "r", number: 1}).ChangedFiles(context.Background())
		httpClient = old
		srv.Close()
		if !ch.Known || len(ch.Files) != total {
			t.Errorf("X-HasMore sent %v: known %v, %d of %d files", header, ch.Known, len(ch.Files), total)
		}
		if header && requests != 2 {
			t.Errorf("%d requests, want 2", requests)
		}
	}
}
