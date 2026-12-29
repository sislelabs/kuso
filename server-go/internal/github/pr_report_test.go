package github

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func TestCompareCommits(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/repos/acme/shop/compare/aaa...bbb") {
			t.Errorf("path %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"commits":[{"sha":"c1","commit":{"message":"Fix cart\n\nlong body","author":{"name":"Sam"}}},{"sha":"c2","author":{"login":"bot"},"commit":{"message":"Bump"}}],"files":[{"filename":"src/cart.ts"}]}`))
	})
	got, err := compareCommits(context.Background(), gh, "acme", "shop", "aaa", "bbb")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Commits) != 2 || got.Commits[0] != (CompareCommit{SHA: "c1", Message: "Fix cart", Author: "Sam"}) || got.Commits[1].Author != "bot" || len(got.Files) != 1 || got.Files[0] != "src/cart.ts" {
		t.Fatalf("compare = %+v", got)
	}
}

func TestUpsertPRCommentEditsItsOwnComment(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	comments := []map[string]any{{"id": 1, "body": "looks good"}}
	var created, edited int
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/acme/shop/issues/7/comments"):
			_ = json.NewEncoder(w).Encode(comments)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/repos/acme/shop/issues/7/comments"):
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			created++
			comments = append(comments, map[string]any{"id": 10 + created, "body": in["body"]})
			_, _ = w.Write([]byte(`{}`))
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/v3/repos/acme/shop/issues/comments/"):
			var in map[string]any
			_ = json.NewDecoder(r.Body).Decode(&in)
			edited++
			for _, c := range comments {
				if fmt.Sprint(c["id"]) == strings.TrimPrefix(r.URL.Path, "/api/v3/repos/acme/shop/issues/comments/") {
					c["body"] = in["body"]
				}
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	const marker = "<!-- kuso:deploy-report -->"
	for i, body := range []string{marker + " v1", marker + " v2", marker + " v2"} {
		if err := upsertPRComment(ctx, gh, "acme", "shop", 7, marker, body); err != nil {
			t.Fatalf("upsert %d: %v", i, err)
		}
	}
	if created != 1 || edited != 1 || len(comments) != 2 || comments[1]["body"] != marker+" v2" || comments[0]["body"] != "looks good" {
		t.Fatalf("created=%d edited=%d comments=%v", created, edited, comments)
	}
}
