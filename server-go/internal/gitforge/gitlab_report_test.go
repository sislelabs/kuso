package gitforge

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func TestGitLab_UpsertCommentEditsItsOwnNote(t *testing.T) {
	var mu sync.Mutex
	notes := []map[string]any{{"id": 1, "body": "nice"}}
	var created, edited int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		const base = "/api/v4/projects/group%2Fapp/merge_requests/7/notes"
		p := r.URL.EscapedPath()
		switch {
		case r.Method == "GET" && p == base:
			_ = json.NewEncoder(w).Encode(notes)
		case r.Method == "POST" && p == base:
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			created++
			notes = append(notes, map[string]any{"id": 100 + created, "body": in["body"]})
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "PUT" && strings.HasPrefix(p, base+"/"):
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			edited++
			id, _ := strconv.Atoi(strings.TrimPrefix(p, base+"/"))
			for _, n := range notes {
				if n["id"] == id {
					n["body"] = in["body"]
				}
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "true")
	prev := httpClient
	httpClient = srv.Client()
	t.Cleanup(func() { httpClient = prev })

	g, err := NewGitLab(srv.URL+"/group/app", "t")
	if err != nil {
		t.Fatal(err)
	}
	const marker = "<!-- kuso:deploy-report -->"
	for _, body := range []string{marker + " a", marker + " b"} {
		if err := g.UpsertComment(context.Background(), 7, marker, body); err != nil {
			t.Fatal(err)
		}
	}
	if created != 1 || edited != 1 || notes[1]["body"] != marker+" b" || notes[0]["body"] != "nice" {
		t.Fatalf("created=%d edited=%d notes=%v", created, edited, notes)
	}
}
