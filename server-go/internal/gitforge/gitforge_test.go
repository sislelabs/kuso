package gitforge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"kuso/server/internal/github"
)

func payload(t *testing.T, name string, edit func(m map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	if edit == nil {
		return raw
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	edit(m)
	out, _ := json.Marshal(m)
	return out
}

func attrs(m map[string]any) map[string]any { return m["object_attributes"].(map[string]any) }

func TestParseGitLabMergeRequest(t *testing.T) {
	t.Parallel()
	ev, skip := ParseGitLabMergeRequest(payload(t, "gitlab_mr_open.json", nil))
	if skip != "" {
		t.Fatalf("skip = %q", skip)
	}
	if ev.Action != github.PRActionOpened || ev.Number != 1 || ev.RepoID != "gitlab.example.com/gitlabhq/gitlab-test" ||
		ev.HeadRef != "ms-viewport" || ev.BaseRef != "master" || ev.HeadSHA != "da1560886d4f094c3e6c9ef40349f7d38b5d27d7" ||
		ev.Fork || ev.AuthorTrusted || fmt.Sprint(ev.Labels) != "[API]" || ev.CreatedAt.IsZero() {
		t.Fatalf("event = %+v", ev)
	}

	cases := []struct {
		name string
		edit func(m map[string]any)
		want string
		skip bool
	}{
		{"push to the MR", func(m map[string]any) { attrs(m)["action"] = "update"; attrs(m)["oldrev"] = "aaaa" }, github.PRActionSynchronize, false},
		{"marked ready", func(m map[string]any) {
			attrs(m)["action"] = "update"
			m["changes"] = map[string]any{"draft": map[string]any{"previous": true, "current": false}}
		}, github.PRActionReadyForReview, false},
		{"label added", func(m map[string]any) {
			attrs(m)["action"] = "update"
			m["changes"] = map[string]any{"labels": map[string]any{
				"previous": []any{map[string]any{"title": "API"}},
				"current":  []any{map[string]any{"title": "API"}, map[string]any{"title": "preview"}}}}
		}, github.PRActionLabeled, false},
		{"title edit", func(m map[string]any) { attrs(m)["action"] = "update" }, "", true},
		{"merged", func(m map[string]any) { attrs(m)["action"] = "merge"; attrs(m)["state"] = "merged" }, github.PRActionClosed, false},
		{"closed", func(m map[string]any) { attrs(m)["action"] = "close" }, github.PRActionClosed, false},
		{"approved", func(m map[string]any) { attrs(m)["action"] = "approved" }, "", true},
		{"old timestamp format", func(m map[string]any) { attrs(m)["created_at"] = "2013-12-03 17:23:34 UTC" }, github.PRActionOpened, false},
		{"fork", func(m map[string]any) { attrs(m)["source_project_id"] = 99 }, github.PRActionOpened, false},
	}
	for _, c := range cases {
		ev, skip := ParseGitLabMergeRequest(payload(t, "gitlab_mr_open.json", c.edit))
		if c.skip {
			if skip == "" {
				t.Errorf("%s: want skip, got %+v", c.name, ev)
			}
			continue
		}
		if skip != "" || ev.Action != c.want {
			t.Errorf("%s: action=%v skip=%q, want %s", c.name, ev, skip, c.want)
			continue
		}
		switch c.name {
		case "label added":
			if fmt.Sprint(ev.AddedLabels) != "[preview]" {
				t.Errorf("added labels = %v", ev.AddedLabels)
			}
		case "old timestamp format":
			if ev.CreatedAt.IsZero() {
				t.Error("old-format created_at not parsed")
			}
		case "fork":
			if !ev.Fork {
				t.Error("source project != target project must be a fork")
			}
		}
	}
}

func TestParseGiteaPullRequest(t *testing.T) {
	t.Parallel()
	ev, skip := ParseGiteaPullRequest(payload(t, "gitea_pr_opened.json", nil))
	if skip != "" {
		t.Fatal(skip)
	}
	if ev.Action != github.PRActionOpened || ev.Number != 3 || ev.RepoID != "gitea.example.com/acme/shop" ||
		ev.HeadRef != "checkout" || !ev.Draft || ev.Fork || fmt.Sprint(ev.Labels) != "[preview]" {
		t.Fatalf("event = %+v", ev)
	}
	sync, _ := ParseGiteaPullRequest(payload(t, "gitea_pr_opened.json", func(m map[string]any) { m["action"] = "synchronized" }))
	if sync == nil || sync.Action != github.PRActionSynchronize {
		t.Fatalf("synchronized = %+v", sync)
	}
	ready, _ := ParseGiteaPullRequest(payload(t, "gitea_pr_opened.json", func(m map[string]any) {
		m["action"] = "edited"
		m["pull_request"].(map[string]any)["title"] = "add checkout"
	}))
	if ready == nil || ready.Action != github.PRActionReadyForReview {
		t.Fatalf("edited out of WIP = %+v", ready)
	}
	if _, skip := ParseGiteaPullRequest(payload(t, "gitea_pr_opened.json", func(m map[string]any) { m["action"] = "edited" })); skip == "" {
		t.Error("edit that keeps WIP must be skipped")
	}
	fork, _ := ParseGiteaPullRequest(payload(t, "gitea_pr_opened.json", func(m map[string]any) {
		head := m["pull_request"].(map[string]any)["head"].(map[string]any)
		head["repo"].(map[string]any)["full_name"] = "mallory/shop"
	}))
	if fork == nil || !fork.Fork {
		t.Fatalf("fork not detected: %+v", fork)
	}
}

// fakeGitLab serves the GitLab API endpoints kuso calls.
type fakeGitLab struct {
	mu       sync.Mutex
	mr       map[string]any
	member   int // access level; 0 = 404
	diffs    [][]map[string]string
	statuses []map[string]any
	posted   []map[string]string
	token    string
}

func (f *fakeGitLab) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("PRIVATE-TOKEN") != f.token {
			w.WriteHeader(401)
			return
		}
		p := r.URL.EscapedPath()
		const base = "/api/v4/projects/group%2Fsub%2Fapp"
		switch {
		case r.Method == "GET" && p == base+"/merge_requests/7":
			_ = json.NewEncoder(w).Encode(f.mr)
		case r.Method == "GET" && strings.HasPrefix(p, base+"/members/all/"):
			if f.member == 0 {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]int{"access_level": f.member})
		case r.Method == "GET" && p == base+"/merge_requests/7/diffs":
			page := 1
			_, _ = fmt.Sscan(r.URL.Query().Get("page"), &page)
			if page < len(f.diffs) {
				w.Header().Set("X-Next-Page", fmt.Sprint(page+1))
			}
			_ = json.NewEncoder(w).Encode(f.diffs[page-1])
		case r.Method == "GET" && strings.HasPrefix(p, base+"/repository/commits/"):
			_ = json.NewEncoder(w).Encode(f.statuses)
		case r.Method == "POST" && strings.HasPrefix(p, base+"/statuses/"):
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			body["sha"] = strings.TrimPrefix(p, base+"/statuses/")
			f.posted = append(f.posted, body)
			_, _ = w.Write([]byte(`{}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, p)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	// The production client refuses loopback and plain http; the fake
	// lives on both.
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "true")
	prev := httpClient
	httpClient = srv.Client()
	t.Cleanup(func() { httpClient = prev })
	return srv
}

func TestGitLab_ConfirmUsesTheAPIsView(t *testing.T) {
	t.Parallel()
	f := &fakeGitLab{token: "glpat-x", mr: map[string]any{
		"iid": 7, "state": "opened", "draft": true, "sha": "1111111111111111111111111111111111111111",
		"source_branch": "feat", "target_branch": "main", "source_project_id": 2, "target_project_id": 1,
		"labels": []string{"preview"}, "author": map[string]any{"id": 5, "username": "ext"},
	}}
	srv := f.serve(t)
	g, err := NewGitLab(srv.URL+"/group/sub/app.git", "glpat-x")
	if err != nil {
		t.Fatal(err)
	}
	// The payload claims a same-repo, non-draft MR at another commit.
	pr := &github.PullRequestEvent{Number: 7, HeadSHA: "2222222222222222222222222222222222222222", HeadRef: "main"}
	if err := g.Confirm(context.Background(), pr); err != nil {
		t.Fatal(err)
	}
	if pr.HeadSHA != "1111111111111111111111111111111111111111" || pr.HeadRef != "feat" || !pr.Draft || !pr.Fork || pr.AuthorTrusted {
		t.Fatalf("confirmed = %+v", pr)
	}
	f.member = gitlabDeveloper
	if err := g.Confirm(context.Background(), pr); err != nil || !pr.AuthorTrusted {
		t.Fatalf("developer on the target project must be trusted: %+v, %v", pr, err)
	}
	f.mr["state"] = "merged"
	if err := g.Confirm(context.Background(), pr); err == nil {
		t.Fatal("a merged MR must not be confirmed")
	}
}

func TestGitLab_ChangedFilesPages(t *testing.T) {
	t.Parallel()
	f := &fakeGitLab{token: "t", mr: map[string]any{"iid": 7, "state": "opened", "source_project_id": 1, "target_project_id": 1},
		diffs: [][]map[string]string{
			{{"old_path": "apps/api/a.go", "new_path": "apps/api/a.go"}},
			{{"old_path": "apps/docs/x.md", "new_path": "apps/web/x.md"}},
		}}
	g, _ := NewGitLab(f.serve(t).URL+"/group/sub/app", "t")
	if err := g.Confirm(context.Background(), &github.PullRequestEvent{Number: 7}); err != nil {
		t.Fatal(err)
	}
	ch := g.ChangedFiles(context.Background())
	if !ch.Known || strings.Join(ch.Files, " ") != "apps/api/a.go apps/web/x.md apps/docs/x.md" {
		t.Fatalf("changes = %+v", ch)
	}
}

func TestGitLab_StatusesAndCI(t *testing.T) {
	t.Parallel()
	f := &fakeGitLab{token: "t"}
	g, _ := NewGitLab(f.serve(t).URL+"/group/sub/app", "t")
	if err := g.PostStatus(context.Background(), "abc", github.CommitStatusInput{State: "failure", Context: "kuso/web", Description: "Build failed"}); err != nil {
		t.Fatal(err)
	}
	if len(f.posted) != 1 || f.posted[0]["state"] != "failed" || f.posted[0]["name"] != "kuso/web" || f.posted[0]["sha"] != "abc" {
		t.Fatalf("posted = %+v", f.posted)
	}

	check := func(sts []map[string]any) github.CIVerdict {
		f.mu.Lock()
		f.statuses = sts
		f.mu.Unlock()
		v, err := g.CIVerdict(context.Background(), "abc")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := check(nil); v.State != github.CIStatePending || !v.NoChecks {
		t.Errorf("no jobs = %+v", v)
	}
	if v := check([]map[string]any{{"name": "kuso/web", "status": "pending"}, {"name": "test", "status": "running"}}); v.State != github.CIStatePending || v.NoChecks {
		t.Errorf("running job = %+v", v)
	}
	if v := check([]map[string]any{{"name": "lint", "status": "failed", "allow_failure": true}, {"name": "test", "status": "success"}, {"name": "kuso/web", "status": "failed"}}); v.State != github.CIStateSuccess {
		t.Errorf("allowed failure + kuso's own status must not fail CI: %+v", v)
	}
	if v := check([]map[string]any{{"name": "test", "status": "failed"}}); v.State != github.CIStateFailure || v.Failed != "test" {
		t.Errorf("failed job = %+v", v)
	}
}

func TestRepoAPI_RefusesPlainHTTPUnlessPrivateAllowed(t *testing.T) {
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "")
	if _, _, err := repoAPI("http://gitlab.internal/group/app.git"); err == nil {
		t.Fatal("plain http repo accepted: the token would travel in the clear")
	}
	if root, _, err := repoAPI("https://gitlab.example.com/group/app.git"); err != nil || root != "https://gitlab.example.com" {
		t.Fatalf("https repo: %q %v", root, err)
	}
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "true")
	if root, _, err := repoAPI("http://gitlab.internal/group/app.git"); err != nil || root != "http://gitlab.internal" {
		t.Fatalf("allowed private http: %q %v", root, err)
	}
}
