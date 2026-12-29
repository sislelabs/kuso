package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestMergedBumpPRPicksOnlyMergedRenovatePRs(t *testing.T) {
	t.Parallel()
	const same = `{"full_name":"acme/shop"}`
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/repos/acme/shop/commits/abc123/pulls") {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`[
			{"number":1,"title":"Open bump","head":{"ref":"renovate/a","repo":` + same + `},"base":{"repo":` + same + `}},
			{"number":2,"title":"Feature","merged_at":"2026-12-01T10:00:00Z","head":{"ref":"feature/x","repo":` + same + `},"base":{"repo":` + same + `}},
			{"number":3,"title":"Fork bump","merged_at":"2026-12-01T10:00:00Z","head":{"ref":"renovate/b","repo":{"full_name":"evil/shop"}},"base":{"repo":` + same + `}},
			{"number":4,"title":"Update next to v15.1","node_id":"PR_kw4","html_url":"https://github.com/acme/shop/pull/4","merged_at":"2026-12-01T10:00:00Z","head":{"ref":"renovate/next-15.x","repo":` + same + `},"base":{"repo":` + same + `}}
		]`))
	})
	got, ok, err := mergedBumpPR(context.Background(), gh, "acme", "shop", "abc123")
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := MergedBump{Number: 4, Title: "Update next to v15.1", URL: "https://github.com/acme/shop/pull/4", HeadRef: "renovate/next-15.x", NodeID: "PR_kw4"}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestMergedBumpPRNoneForANonBumpCommit(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"number":2,"merged_at":"2026-12-01T10:00:00Z","head":{"ref":"feature/x","repo":{"full_name":"acme/shop"}},"base":{"repo":{"full_name":"acme/shop"}}}]`))
	})
	if _, ok, err := mergedBumpPR(context.Background(), gh, "acme", "shop", "abc123"); ok || err != nil {
		t.Fatalf("ok=%v err=%v, want not a bump", ok, err)
	}
}

func TestMergedBumpPRError(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	if _, _, err := mergedBumpPR(context.Background(), gh, "acme", "shop", "abc123"); err == nil {
		t.Fatal("want the lookup error")
	}
}

func TestRevertBumpPROpensOnce(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var open []map[string]any
	mutations := 0
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/repos/acme/shop/pulls"):
			if r.URL.Query().Get("state") != "open" {
				t.Errorf("listed state %q", r.URL.Query().Get("state"))
			}
			_ = json.NewEncoder(w).Encode(open)
		case r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
			var in struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if !strings.Contains(in.Query, "revertPullRequest(input: {pullRequestId: $id, title: $title, body: $body})") ||
				in.Variables["id"] != "PR_kw4" || in.Variables["title"] != `Revert "Update next to v15.1"` || in.Variables["body"] != "it broke" {
				t.Errorf("mutation %+v", in)
			}
			mutations++
			open = append(open, map[string]any{"number": 9, "title": in.Variables["title"], "html_url": "https://github.com/acme/shop/pull/9",
				"head": map[string]any{"ref": "revert-4-renovate/next-15.x"}})
			_, _ = w.Write([]byte(`{"data":{"revertPullRequest":{"revertPullRequest":{"number":9,"url":"https://github.com/acme/shop/pull/9"}}}}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	pr := MergedBump{Number: 4, Title: "Update next to v15.1", HeadRef: "renovate/next-15.x", NodeID: "PR_kw4"}
	first, err := revertBumpPR(context.Background(), gh, "acme", "shop", pr, "it broke")
	if err != nil || first.Existing || first.Number != 9 || first.URL != "https://github.com/acme/shop/pull/9" {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	second, err := revertBumpPR(context.Background(), gh, "acme", "shop", pr, "it broke")
	if err != nil || !second.Existing || second.URL != first.URL {
		t.Fatalf("second = %+v err=%v", second, err)
	}
	if mutations != 1 {
		t.Fatalf("mutations = %d, want 1", mutations)
	}
}

func TestRevertBumpPRFindsRevertByBranch(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		_, _ = w.Write([]byte(`[{"number":9,"title":"Roll back next","html_url":"u9","head":{"ref":"revert-4-renovate/next-15.x"}}]`))
	})
	got, err := revertBumpPR(context.Background(), gh, "acme", "shop", MergedBump{Number: 4, Title: "Update next", NodeID: "x"}, "")
	if err != nil || !got.Existing || got.Number != 9 {
		t.Fatalf("got %+v err=%v", got, err)
	}
}

func TestRevertBumpPRGraphQLError(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"revertPullRequest":null},"errors":[{"message":"Resource not accessible by integration"}]}`))
	})
	_, err := revertBumpPR(context.Background(), gh, "acme", "shop", MergedBump{Number: 4, Title: "t", NodeID: "x"}, "")
	if err == nil || !strings.Contains(err.Error(), "Resource not accessible by integration") {
		t.Fatalf("err = %v", err)
	}
}

func TestGraphQLURL(t *testing.T) {
	t.Parallel()
	for base, want := range map[string]string{
		"https://api.github.com/":         "https://api.github.com/graphql",
		"https://ghe.example.com/api/v3/": "https://ghe.example.com/api/graphql",
	} {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		if got := graphqlURL(u); got != want {
			t.Errorf("graphqlURL(%s) = %s, want %s", base, got, want)
		}
	}
}
