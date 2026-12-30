package handlers

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

const hookSHA = "46fe4156ba59e4cd0afd264febce9890068f253d"

type fakeHookBuilds struct {
	token         string
	webhookSecret string
	branches      []string
	watchPaths    []string
	created       []builds.CreateBuildRequest
	// linear answers PushOnlyAdded; asked counts the calls.
	linear    bool
	asked     int
	createErr error
	cancelled []string
}

func (f *fakeHookBuilds) CancelBranchBuilds(_ context.Context, _, _, branch, _ string) (int, error) {
	f.cancelled = append(f.cancelled, branch)
	return 1, nil
}

func (f *fakeHookBuilds) PushOnlyAdded(context.Context, string, string, string, string) bool {
	f.asked++
	return f.linear
}

func (f *fakeHookBuilds) VerifyDeployHook(_ context.Context, _, _, presented string) bool {
	return f.token != "" && presented == f.token
}

func (f *fakeHookBuilds) DeployHookWebhookSecret(context.Context, string, string) (string, error) {
	return f.webhookSecret, nil
}

func (f *fakeHookBuilds) DeployedBranches(context.Context, string, string) ([]string, error) {
	return f.branches, nil
}

func (f *fakeHookBuilds) WatchPaths(context.Context, string, string) ([]string, error) {
	return f.watchPaths, nil
}

func (f *fakeHookBuilds) CreateWithOutcome(_ context.Context, _, _ string, req builds.CreateBuildRequest) (builds.CreateOutcome, error) {
	if f.createErr != nil {
		return builds.CreateOutcome{}, f.createErr
	}
	f.created = append(f.created, req)
	return builds.CreateOutcome{Build: &kube.KusoBuild{}}, nil
}

func hookServer(f *fakeHookBuilds) http.Handler {
	r := chi.NewRouter()
	(&DeployHookHandler{Hooks: f, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).MountPublic(r)
	return r
}

func postHook(h http.Handler, path, event, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if event != "" {
		req.Header.Set("X-GitHub-Event", event)
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestDeployHook_Bitbucket(t *testing.T) {
	t.Parallel()
	const sha, other = "46fe4156ba59e4cd0afd264febce9890068f253d", "1111111111111111111111111111111111111111"
	change := func(branch, hash string) string {
		return `{"new":{"type":"branch","name":"` + branch + `","target":{"hash":"` + hash + `"}}}`
	}
	want := func(branch, hash string) builds.CreateBuildRequest {
		return builds.CreateBuildRequest{Branch: branch, Ref: hash, TriggeredBy: "webhook", TrackedBranchOnly: true}
	}
	cloud := func(changes string) string { return `{"push":{"changes":[` + changes + `]}}` }
	for name, c := range map[string]struct {
		event, body string
		want        []builds.CreateBuildRequest
	}{
		"push to a deployed branch": {"repo:push", cloud(change("main", sha)), []builds.CreateBuildRequest{want("main", sha)}},
		"push to another branch":    {"repo:push", cloud(change("feature-x", sha)), nil},
		"one push, three branches":  {"repo:push", cloud(change("feature-x", sha) + "," + change("staging", other) + "," + change("main", sha)), []builds.CreateBuildRequest{want("staging", other), want("main", sha)}},
		"branch deleted":            {"repo:push", cloud(`{"new":null,"old":{"type":"branch","name":"main"}}`), nil},
		"skip ci":                   {"repo:push", cloud(strings.Replace(change("main", sha), `"hash"`, `"message":"docs [skip ci]","hash"`, 1)), nil},
		"tag":                       {"repo:push", cloud(`{"new":{"type":"tag","name":"main","target":{"hash":"` + sha + `"}}}`), nil},
		"comment":                   {"issue:comment_created", `{"comment":{"id":1}}`, nil},
		"Data Center push":          {"repo:refs_changed", `{"changes":[{"ref":{"id":"refs/heads/main","type":"BRANCH"},"toHash":"` + sha + `","type":"UPDATE"}]}`, []builds.CreateBuildRequest{want("main", sha)}},
		"Data Center delete":        {"repo:refs_changed", `{"changes":[{"ref":{"id":"refs/heads/main","type":"BRANCH"},"toHash":"0000000000000000000000000000000000000000","type":"DELETE"}]}`, nil},
	} {
		f := &fakeHookBuilds{token: "tok", branches: []string{"main", "staging"}}
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(c.body))
		req.Header.Set("X-Event-Key", c.event)
		rec := httptest.NewRecorder()
		hookServer(f).ServeHTTP(rec, req)
		if !reflect.DeepEqual(f.created, c.want) {
			t.Errorf("%s: builds = %+v, want %+v", name, f.created, c.want)
		}
		if skipped := strings.Contains(rec.Body.String(), "skipped"); rec.Code >= 300 || skipped != (c.want == nil) {
			t.Errorf("%s: HTTP %d %s", name, rec.Code, rec.Body)
		}
	}
}

// A hook push builds what the same push through the GitHub App would, and
// builds when the payload can't say which files changed.
func TestDeployHook_PushFollowsWatchPathsAndSkipDirectives(t *testing.T) {
	t.Parallel()
	const older = "1111111111111111111111111111111111111111"
	body := func(before, message, file string, more string) string {
		return `{"ref":"refs/heads/main","before":"` + before + `","after":"` + hookSHA + `","commits":[` +
			`{"id":"` + hookSHA + `","message":"` + message + `","added":[],"modified":["` + file + `"],"removed":[]},` +
			`{"id":"` + older + `","message":"older","added":[],"modified":[],"removed":[]}]` + more + `}`
	}
	for name, c := range map[string]struct {
		body  string
		paths []string
		skip  string
	}{
		"file outside the watch paths": {body(older, "docs", "README.md", ""), []string{"apps/web/**"}, "watch paths"},
		"file inside them":             {body(older, "fix", "apps/web/a.ts", ""), []string{"apps/web/**"}, ""},
		"no watch paths":               {body(older, "docs", "README.md", ""), []string{""}, ""},
		"skip directive":               {body(older, "docs [skip ci]", "apps/web/a.ts", ""), nil, "[skip ci]"},
		"new branch":                   {body(strings.Repeat("0", 40), "docs", "README.md", ""), []string{"apps/web/**"}, ""},
		"GitLab cut the commit list":   {body(older, "docs", "README.md", `,"total_commits_count":30`), []string{"apps/web/**"}, ""},
		"Gitea cut the commit list":    {body(older, "docs", "README.md", `,"total_commits":30`), []string{"apps/web/**"}, ""},
	} {
		for header, event := range map[string]string{"X-GitHub-Event": "push", "X-Gitlab-Event": "Push Hook"} {
			f := &fakeHookBuilds{token: "tok", branches: []string{"main"}, watchPaths: c.paths, linear: true}
			req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/web/tok", strings.NewReader(c.body))
			req.Header.Set(header, event)
			rec := httptest.NewRecorder()
			hookServer(f).ServeHTTP(rec, req)
			if built := len(f.created) == 1; built != (c.skip == "") || !built && (rec.Code != 200 || !strings.Contains(rec.Body.String(), c.skip)) {
				t.Errorf("%s (%s): %d builds, HTTP %d %s", name, event, len(f.created), rec.Code, rec.Body)
			}
		}
	}
}

// deploy-2: GitLab and Gitea don't flag a force push, and list only the
// commits it added. The files of the commits it removed changed too.
func TestDeployHook_UnflaggedForcePushIsNotSkippedByWatchPaths(t *testing.T) {
	t.Parallel()
	const before = "1111111111111111111111111111111111111111"
	push := func(more string) string {
		return `{"ref":"refs/heads/main","before":"` + before + `","after":"` + hookSHA + `","total_commits_count":1,"commits":[` +
			`{"id":"` + hookSHA + `","message":"web","added":[],"modified":["web/index.html"],"removed":[]}]` + more + `}`
	}
	for name, c := range map[string]struct {
		body   string
		paths  []string
		linear bool
		builds int
		asked  int
	}{
		"history rewritten":             {push(""), []string{"api/**"}, false, 1, 1},
		"only commits added":            {push(""), []string{"api/**"}, true, 0, 1},
		"a watched file is listed":      {push(""), []string{"web/**"}, false, 1, 0},
		"GitHub says it was not forced": {push(`,"forced":false`), []string{"api/**"}, false, 0, 0},
		"GitHub says it was forced":     {push(`,"forced":true`), []string{"api/**"}, false, 1, 0},
	} {
		f := &fakeHookBuilds{token: "tok", branches: []string{"main"}, watchPaths: c.paths, linear: c.linear}
		req := httptest.NewRequest(http.MethodPost, "/api/hooks/deploy/shop/api/tok", strings.NewReader(c.body))
		req.Header.Set("X-Gitlab-Event", "Push Hook")
		rec := httptest.NewRecorder()
		hookServer(f).ServeHTTP(rec, req)
		if len(f.created) != c.builds || f.asked != c.asked || rec.Code >= 300 {
			t.Errorf("%s: %d builds, host asked %d times, HTTP %d %s; want %d builds, %d questions", name, len(f.created), f.asked, rec.Code, rec.Body, c.builds, c.asked)
		}
	}
}

// deploy-1: a late push is answered 200, or the git host marks the webhook
// as failing.
func TestDeployHook_LatePushIsSkippedNotFailed(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}, createErr: &builds.SupersededError{Ref: hookSHA, Newer: "2222222222222222222222222222222222222222", Branch: "main"}}
	rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", "push", `{"ref":"refs/heads/main","after":"`+hookSHA+`"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "is older than 222222") {
		t.Errorf("HTTP %d %s, want 200 skipped", rec.Code, rec.Body)
	}
}

// A removed branch builds nothing and stops its running builds: GitLab and
// GitHub say so in a push, Gitea and Forgejo in a "delete" event.
func TestDeployHook_BranchDeleteCancelsItsBuilds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ event, body string }{
		"push with a zero after": {"push", `{"ref":"refs/heads/staging","before":"` + hookSHA + `","after":"0000000000000000000000000000000000000000"}`},
		"Gitea delete event":     {"delete", `{"ref":"staging","ref_type":"branch","sender":{"login":"sam"}}`},
	} {
		f := &fakeHookBuilds{token: "tok", branches: []string{"main", "staging"}}
		rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", c.event, c.body)
		if rec.Code != http.StatusOK || len(f.created) != 0 || len(f.cancelled) != 1 || f.cancelled[0] != "staging" {
			t.Errorf("%s: HTTP %d %s, built %d, cancelled %v; want staging's builds cancelled", name, rec.Code, rec.Body, len(f.created), f.cancelled)
		}
	}
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	if rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", "delete", `{"ref":"v1.0","ref_type":"tag"}`); rec.Code != http.StatusOK || len(f.cancelled) != 0 {
		t.Errorf("tag delete: HTTP %d, cancelled %v; want nothing", rec.Code, f.cancelled)
	}
}

func TestDeployHook_WrongTokenIs404AndBuildsNothing(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	for _, path := range []string{"/api/hooks/deploy/shop/api/nope", "/api/hooks/deploy/shop/api/"} {
		rec := postHook(hookServer(f), path, "", "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
	if len(f.created) != 0 {
		t.Errorf("a bad token started %d build(s)", len(f.created))
	}
}

func TestDeployHook_GitHubPushToDeployedBranchBuildsThatCommit(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main", "develop"}}
	body := `{"ref":"refs/heads/develop","after":"` + hookSHA + `","deleted":false}`
	rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", "push", body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if len(f.created) != 1 || f.created[0].Branch != "develop" || f.created[0].Ref != hookSHA {
		t.Errorf("created = %+v, want develop@%s", f.created, hookSHA)
	}
}

func TestDeployHook_GitHubEventsThatMustNotBuild(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ event, body string }{
		"ping":           {"ping", `{"zen":"hi"}`},
		"other branch":   {"push", `{"ref":"refs/heads/feature","after":"` + hookSHA + `"}`},
		"tag push":       {"push", `{"ref":"refs/tags/v1","after":"` + hookSHA + `"}`},
		"branch deleted": {"push", `{"ref":"refs/heads/main","after":"0000000000000000000000000000000000000000","deleted":true}`},
		"other event":    {"issues", `{}`},
	}
	for name, c := range cases {
		f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
		rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", c.event, c.body)
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200 (a non-2xx makes GitHub mark the hook failed)", name, rec.Code)
		}
		var out struct {
			Skipped string `json:"skipped"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if out.Skipped == "" {
			t.Errorf("%s: response %s should say why it was skipped", name, rec.Body)
		}
		if len(f.created) != 0 {
			t.Errorf("%s: started %d build(s)", name, len(f.created))
		}
	}
}

func TestDeployHook_QueryParamsPickBranchAndCommit(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok?branch=main&ref="+hookSHA, "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if len(f.created) != 1 || f.created[0].Branch != "main" || f.created[0].Ref != hookSHA {
		t.Errorf("created = %+v", f.created)
	}
}

func TestDeployHook_QueryBranchMustBeDeployed(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	rec := postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok?branch=feature", "", "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400; body %s", rec.Code, rec.Body)
	}
	if len(f.created) != 0 {
		t.Errorf("an undeployed ?branch= started %d build(s)", len(f.created))
	}
}

// SEC-9/S-3: a leaked hook URL must not deploy a commit off the tracked
// branches, whether named by ?ref= or by a forged push payload. The hook
// hands that to the build as TrackedBranchOnly.
func TestDeployHook_BuildsOnlyCommitsOfTheBranch(t *testing.T) {
	t.Parallel()
	f := &fakeHookBuilds{token: "tok", branches: []string{"main"}}
	postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok?ref="+hookSHA, "", "")
	postHook(hookServer(f), "/api/hooks/deploy/shop/api/tok", "push",
		`{"ref":"refs/heads/main","after":"`+hookSHA+`"}`)
	if len(f.created) != 2 {
		t.Fatalf("created = %+v, want 2 builds", f.created)
	}
	for _, req := range f.created {
		if !req.TrackedBranchOnly {
			t.Errorf("hook build %+v may check out any commit", req)
		}
	}
}
