package github

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

type fakeForge struct {
	commentErr error
	mu         sync.Mutex
	changes    PRChanges
	listed     int
	statuses   []CommitStatusInput
	comments   []string
}

func (f *fakeForge) ChangedFiles(context.Context) PRChanges {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed++
	return f.changes
}

func (f *fakeForge) PostStatus(_ context.Context, _ string, in CommitStatusInput) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = append(f.statuses, in)
	return nil
}

func (f *fakeForge) PostComment(_ context.Context, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.commentErr != nil {
		return f.commentErr
	}
	f.comments = append(f.comments, body)
	return nil
}

func seedPreviewProj(name, repoURL string, previews kube.KusoPreviewsSpec) seed {
	previews.Enabled = true
	p := &kube.KusoProject{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
		Spec: kube.KusoProjectSpec{
			DefaultRepo: &kube.KusoRepoRef{URL: repoURL, DefaultBranch: "main"},
			Previews:    &previews,
			BaseDomain:  name + ".example.com",
		},
	}
	return typedSeed(kube.GVRProjects, "KusoProject", p)
}

func monoPR(action string, forge Forge) *PullRequestEvent {
	return &PullRequestEvent{
		Action: action, Number: 12, Repo: "example/mono", RepoID: "github.com/example/mono",
		HeadRef: "feat/x", HeadSHA: sha40, BaseRef: "main", Author: "dev", AuthorTrusted: true,
		Forge: forge,
	}
}

func previewsOf(d *Dispatcher, project string, n int, services ...string) map[string]bool {
	out := map[string]bool{}
	for _, s := range services {
		out[s] = envExists(d, fmt.Sprintf("%s-%s-pr-%d", project, s, n))
	}
	return out
}

func TestPreview_WatchPathsMatchThePRChangedFiles(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{}),
		seedMonorepoSvc("mono", "web", "apps/web", []string{"apps/web/**"}),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
		seedMonorepoSvc("mono", "docs", "apps/docs", []string{"apps/docs/**", "packages/ui/**"}),
	)
	f := &fakeForge{changes: PRChanges{Known: true, Files: []string{"apps/api/routes.go", "packages/ui/button.tsx"}}}
	if err := d.handlePullRequest(context.Background(), monoPR(PRActionOpened, f)); err != nil {
		t.Fatal(err)
	}
	got := previewsOf(d, "mono", 12, "web", "api", "docs")
	want := map[string]bool{"web": false, "api": true, "docs": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("previews = %v, want %v", got, want)
	}
	if f.listed != 1 {
		t.Errorf("changed files listed %d times for one event, want 1", f.listed)
	}
}

func TestPreview_UnknownChangedFilesPreviewEveryService(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{}),
		seedMonorepoSvc("mono", "web", "apps/web", []string{"apps/web/**"}),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
	)
	f := &fakeForge{changes: PRChanges{Reason: "pull request changes more files than GitHub lists"}}
	if err := d.handlePullRequest(context.Background(), monoPR(PRActionOpened, f)); err != nil {
		t.Fatal(err)
	}
	if got := previewsOf(d, "mono", 12, "web", "api"); !got["web"] || !got["api"] {
		t.Fatalf("unknown changed files must preview every service, got %v", got)
	}
}

// A sibling with no preview keeps its staging address: rewriting it to
// <svc>-pr-N would point the preview at a host nothing serves.
func TestPreviewHostRewrite_OnlyPreviewedServices(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{}),
		seedMonorepoSvc("mono", "web", "apps/web", nil),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
	)
	proj, err := d.Kube.GetKusoProject(context.Background(), "kuso", "mono")
	if err != nil {
		t.Fatal(err)
	}
	got := d.buildPreviewHostRewrite(context.Background(), proj, previewTarget{pr: 12}, "mono.example.com", map[string]bool{"web": true})
	if got["web.mono.example.com"] != "web-pr-12.mono.example.com" {
		t.Errorf("previewed service not rewritten: %v", got)
	}
	for from, to := range got {
		if strings.Contains(from, "api") || strings.Contains(to, "api-pr-12") {
			t.Errorf("unpreviewed api rewritten: %s -> %s", from, to)
		}
	}
	all := d.buildPreviewHostRewrite(context.Background(), proj, previewTarget{pr: 12}, "mono.example.com", nil)
	if all["api.mono.example.com"] != "api-pr-12.mono.example.com" {
		t.Errorf("nil set must rewrite every service: %v", all)
	}
}

func TestPreview_SkipDrafts(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{SkipDrafts: true}),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
	)
	f := &fakeForge{}
	pr := monoPR(PRActionOpened, f)
	pr.Draft = true
	if err := d.handlePullRequest(context.Background(), pr); err != nil {
		t.Fatal(err)
	}
	if envExists(d, "mono-api-pr-12") {
		t.Fatal("draft PR got a preview with skipDrafts on")
	}
	ready := monoPR(PRActionReadyForReview, f)
	if err := d.handlePullRequest(context.Background(), ready); err != nil {
		t.Fatal(err)
	}
	if !envExists(d, "mono-api-pr-12") {
		t.Fatal("ready_for_review did not deploy the preview")
	}
}

func TestPreview_ReadyForReviewIgnoredWithoutSkipDrafts(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{}),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
	)
	if err := d.handlePullRequest(context.Background(), monoPR(PRActionReadyForReview, &fakeForge{})); err != nil {
		t.Fatal(err)
	}
	if envExists(d, "mono-api-pr-12") {
		t.Fatal("ready_for_review rebuilt a preview no gate held back")
	}
}

func TestPreview_RequireLabel(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("mono", "https://github.com/example/mono", kube.KusoPreviewsSpec{RequireLabel: "preview"}),
		seedMonorepoSvc("mono", "api", "apps/api", nil),
	)
	f := &fakeForge{}
	steps := []struct {
		action, added string
		labels        []string
		want          bool
	}{
		{PRActionOpened, "", nil, false},
		{PRActionLabeled, "bug", []string{"bug"}, false},
		{PRActionSynchronize, "", []string{"bug"}, false},
		{PRActionLabeled, "Preview", []string{"bug", "Preview"}, true},
	}
	for i, s := range steps {
		pr := monoPR(s.action, f)
		pr.Labels = s.labels
		if s.added != "" {
			pr.AddedLabels = []string{s.added}
		}
		if err := d.handlePullRequest(context.Background(), pr); err != nil {
			t.Fatal(err)
		}
		if got := envExists(d, "mono-api-pr-12"); got != s.want {
			t.Fatalf("step %d (%s %v): preview=%v want %v", i, s.action, s.labels, got, s.want)
		}
	}
}

// The GitHub wire format carries draft and the added label.
func TestDispatch_GitHubDraftAndLabelReachTheGates(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("alpha", "https://github.com/example/alpha", kube.KusoPreviewsSpec{SkipDrafts: true, RequireLabel: "preview"}),
		seedSvc("alpha", "api"),
	)
	body := func(action, extra string) []byte {
		return []byte(`{"action":"` + action + `","number":5,
			"pull_request":{"draft":` + extra + `,"head":{"ref":"f","sha":"` + sha40 + `","repo":{"full_name":"example/alpha"}},
			"base":{"ref":"main","repo":{"full_name":"example/alpha"}},"author_association":"OWNER",
			"labels":[{"name":"preview"}]},
			"label":{"name":"preview"},
			"repository":{"full_name":"example/alpha"}}`)
	}
	if err := d.Dispatch(context.Background(), "pull_request", body("labeled", "true")); err != nil {
		t.Fatal(err)
	}
	if envExists(d, "alpha-api-pr-5") {
		t.Fatal("labeled draft deployed despite skipDrafts")
	}
	if err := d.Dispatch(context.Background(), "pull_request", body("ready_for_review", "false")); err != nil {
		t.Fatal(err)
	}
	if !envExists(d, "alpha-api-pr-5") {
		t.Fatal("labeled PR marked ready got no preview")
	}
}

func TestListPRFiles_PagesAndRenames(t *testing.T) {
	t.Parallel()
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page <= 1 {
			w.Header().Set("Link", `<`+"http://"+r.Host+r.URL.Path+`?page=2>; rel="next"`)
			_, _ = w.Write([]byte(`[{"filename":"apps/api/a.go"},{"filename":"apps/web/new.ts","previous_filename":"apps/docs/old.ts"}]`))
			return
		}
		_, _ = w.Write([]byte(`[{"filename":"README.md"}]`))
	})
	got, err := listPRFiles(context.Background(), gh, "example", "mono", 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := "apps/api/a.go apps/web/new.ts apps/docs/old.ts README.md"; strings.Join(got, " ") != want {
		t.Fatalf("files = %v, want %s", got, want)
	}
}

func TestListPRFiles_AtGitHubsCapIsUnknown(t *testing.T) {
	t.Parallel()
	page100 := "[" + strings.TrimSuffix(strings.Repeat(`{"filename":"f"},`, 100), ",") + "]"
	gh := fakeGH(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 30 {
			if page == 0 {
				page = 1
			}
			w.Header().Set("Link", `<http://`+r.Host+r.URL.Path+`?page=`+strconv.Itoa(page+1)+`>; rel="next"`)
		}
		_, _ = w.Write([]byte(page100))
	})
	if _, err := listPRFiles(context.Background(), gh, "example", "mono", 3); err != ErrPRFilesTruncated {
		t.Fatalf("err = %v, want ErrPRFilesTruncated", err)
	}
}
