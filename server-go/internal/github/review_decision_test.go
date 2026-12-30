package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// prConversation is a GitHub PR's comments; the first `down` calls fail.
type prConversation struct {
	down     int
	comments []string
}

func (g *prConversation) RoundTrip(r *http.Request) (*http.Response, error) {
	code, out := 200, any(map[string]string{})
	switch {
	case g.down > 0:
		g.down--
		code = 503
	case r.Method == http.MethodGet:
		list := []map[string]any{}
		for i, c := range g.comments {
			list = append(list, map[string]any{"id": i + 1, "body": c})
		}
		out = list
	default:
		var in struct{ Body string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return nil, err
		}
		if r.Method == http.MethodPost {
			g.comments = append(g.comments, in.Body)
		} else {
			g.comments[0] = in.Body
		}
	}
	b, err := json.Marshal(out)
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, err
}

func TestReviewDecision_ReachesThePRAndTheProject(t *testing.T) {
	t.Parallel()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{GitHub: &kube.KusoProjectGithubSpec{InstallationID: 7}}}
	proj.Name, proj.Namespace = "alpha", "kuso"
	pr := &prConversation{down: 2}
	sent := &recordingEmitter{}
	d := newDispatcher(t, typedSeed(kube.GVRProjects, "KusoProject", proj))
	d.Notifier = sent
	d.Client = &Client{cfg: &Config{}, transports: map[int64]http.RoundTripper{7: pr}}
	rev := db.PreviewReview{ID: "r1", Project: "alpha", Repo: "github.com/example/web", PRNumber: 7, PRTitle: "Checkout",
		Decision: "changes_requested", DecidedBy: "client@example.com", DecisionComment: "@everyone ``` <!-- kuso:deploy-report --> [x]**(https://evil.example)"}

	d.announceReviewDecision(rev, []time.Duration{0, 0, 0})
	if len(sent.events) != 1 || !strings.Contains(sent.events[0].Title, "Changes requested") || !strings.Contains(sent.events[0].Body, "not on the pull request yet") {
		t.Fatalf("notifications = %+v", sent.events)
	}
	if b := sent.events[0].Body; strings.Contains(b, "@everyone") || strings.Contains(b, "<!--") || strings.ContainsAny(b, "[]*") {
		t.Errorf("the reviewer's text is live in the notification: %q", b)
	}
	if len(pr.comments) != 1 {
		t.Fatalf("comments = %q, want the decision once GitHub answers again", pr.comments)
	}
	if c := pr.comments[0]; !strings.Contains(c, "````text\n@everyone ```") || strings.Contains(c, "<!-- kuso:deploy-report") {
		t.Errorf("the reviewer's text is live in the comment: %q", c)
	}
	rev.Decision, rev.DecisionComment = "approved", ""
	d.announceReviewDecision(rev, nil)
	if len(pr.comments) != 1 || !strings.Contains(pr.comments[0], "Preview approved") {
		t.Errorf("comments after a second decision = %q", pr.comments)
	}
}

func TestReviewerLink_OnePerPRAndOpenAfterReopen(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	ctx := context.Background()
	if _, err := database.Exec(`TRUNCATE "PreviewReview"`); err != nil {
		t.Fatal(err)
	}
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/web", "main", true, 5), seedSvc("alpha", "web"),
		seedSvcWithRepo("alpha", "api", "https://github.com/example/api", nil))
	d.DB, d.PreviewDB, d.ReviewBaseURL = database, &recordingPreviewDB{}, "https://review.example.com/r"
	send := func(action, repo string) {
		t.Helper()
		var wire prEvent
		if err := json.Unmarshal(prBody(action, repo, repo, "feat/x", 8), &wire); err != nil {
			t.Fatal(err)
		}
		pr := wire.neutral()
		pr.Forge = &fakeForge{}
		if err := d.handlePullRequest(ctx, pr); err != nil {
			t.Fatalf("%s %s: %v", action, repo, err)
		}
	}
	// links lists the PR's reviewer rows as "repo token open".
	links := func() map[string]string {
		t.Helper()
		rows, err := database.Query(`SELECT "repo", token, "closedAt" IS NULL FROM "PreviewReview" WHERE project = 'alpha' AND "prNumber" = 8`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]string{}
		for rows.Next() {
			var repo, token string
			var open bool
			if err := rows.Scan(&repo, &token, &open); err != nil {
				t.Fatal(err)
			}
			if out[repo] != "" {
				t.Errorf("%s has two reviewer links", repo)
			}
			if !open {
				token = "closed"
			}
			out[repo] = token
		}
		return out
	}
	const web, api = "github.com/example/web", "github.com/example/api"
	send("opened", "example/web")
	send("opened", "example/api")
	first := links()
	if len(first) != 2 || first[web] == first[api] {
		t.Fatalf("links = %v, want one per repo", first)
	}
	send("closed", "example/web")
	if got := links(); got[web] != "closed" || got[api] != first[api] {
		t.Errorf("links after web's PR closed = %v", got)
	}
	send("reopened", "example/web")
	if got := links(); got[web] != first[web] {
		t.Errorf("web's link after the reopen = %q, want %q", got[web], first[web])
	}
}

func TestReviewerLink_ConcurrentEventsShareOne(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	for i := range 20 {
		var wg sync.WaitGroup
		ids, created := make([]string, 2), make([]bool, 2)
		for j := range ids {
			wg.Go(func() {
				rev, isNew, err := database.CreatePreviewReview(context.Background(), db.PreviewReview{Project: "race", Repo: "github.com/a/b", PRNumber: 100 + i})
				if err != nil {
					t.Error(err)
					return
				}
				ids[j], created[j] = rev.ID, isNew
			})
		}
		wg.Wait()
		if ids[0] != ids[1] || created[0] == created[1] {
			t.Fatalf("PR %d: rows %q, created %v", 100+i, ids, created)
		}
	}
}

func TestReviewDecision_LateRetryDoesNotReplaceANewerOne(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	ctx := context.Background()
	proj := &kube.KusoProject{Spec: kube.KusoProjectSpec{GitHub: &kube.KusoProjectGithubSpec{InstallationID: 7}}}
	proj.Name, proj.Namespace = "alpha", "kuso"
	pr := &prConversation{}
	d := newDispatcher(t, typedSeed(kube.GVRProjects, "KusoProject", proj))
	d.DB = database
	d.Client = &Client{cfg: &Config{}, transports: map[int64]http.RoundTripper{7: pr}}
	row, _, err := database.CreatePreviewReview(ctx, db.PreviewReview{Project: "alpha", Repo: "github.com/example/web", PRNumber: 77})
	if err != nil {
		t.Fatal(err)
	}
	decide := func(decision string) db.PreviewReview {
		t.Helper()
		if err := database.SetPreviewReviewDecision(ctx, row.Token, decision, "", "c"); err != nil {
			t.Fatal(err)
		}
		rev, err := database.GetPreviewReviewByToken(ctx, row.Token)
		if err != nil {
			t.Fatal(err)
		}
		return *rev
	}
	older, newer := decide("approved"), decide("denied")
	decide("denied") // sent again: nothing new to announce
	d.announceReviewDecision(newer, nil)
	d.announceReviewDecision(older, nil)
	if len(pr.comments) != 1 || !strings.Contains(pr.comments[0], "Preview denied") {
		t.Errorf("comments = %q, want the newer decision", pr.comments)
	}
}

func TestReviewerLink_OldRowIsNotGivenToAnotherReposPR(t *testing.T) {
	t.Parallel()
	database := openTestDB(t)
	ctx := context.Background()
	if _, err := database.Exec(`TRUNCATE "PreviewReview"`); err != nil {
		t.Fatal(err)
	}
	old, _, err := database.CreatePreviewReview(ctx, db.PreviewReview{Project: "old-rows", PRNumber: 9, HeadRef: "feat/web", PRAuthor: "ann"})
	if err != nil {
		t.Fatal(err)
	}
	other, created, err := database.CreatePreviewReview(ctx, db.PreviewReview{Project: "old-rows", Repo: "github.com/a/api", PRNumber: 9, HeadRef: "feat/api", PRAuthor: "bob"})
	if err != nil || !created || other.ID == old.ID {
		t.Errorf("another repo's PR: created %v, err %v, same link %v", created, err, other.ID == old.ID)
	}
	same, created, err := database.CreatePreviewReview(ctx, db.PreviewReview{Project: "old-rows", Repo: "github.com/a/web", PRNumber: 9, HeadRef: "feat/web", PRAuthor: "ann"})
	if err != nil || created || same.ID != old.ID {
		t.Errorf("the row's own PR: created %v, err %v", created, err)
	}
}

// The link's token can't be read back, so a comment that didn't post must
// not be the PR's only chance of one. A review somebody decided is kept.
func TestReviewerLink_AfterACommentThatFailed(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	if _, err := database.Exec(`TRUNCATE "PreviewReview"`); err != nil {
		t.Fatal(err)
	}
	proj := &kube.KusoProject{}
	proj.Name = "alpha"
	d := newDispatcher(t)
	d.DB, d.ReviewBaseURL = database, "https://review.example.com/r"
	forge := &fakeForge{commentErr: errors.New("502 from the forge")}
	pr := &PullRequestEvent{Forge: forge, RepoID: "github.com/example/web", Number: 9}
	d.ensureReviewerSurface(ctx, proj, pr)
	forge.commentErr = nil
	for range 2 {
		d.ensureReviewerSurface(ctx, proj, pr)
	}
	if len(forge.comments) != 1 {
		t.Fatalf("comments = %q, want one link once the forge answers", forge.comments)
	}
	_, token, _ := strings.Cut(forge.comments[0], "https://review.example.com/r#")
	token, _, _ = strings.Cut(token, "\n")
	rev, err := database.GetPreviewReviewByToken(ctx, token)
	if err != nil {
		t.Fatalf("the posted link opens nothing: %v", err)
	}
	if err := database.SetPreviewReviewDecision(ctx, token, "approved", "", "x"); err != nil {
		t.Fatal(err)
	}
	if err := database.DropUnpostedReview(ctx, rev.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GetPreviewReviewByToken(ctx, token); err != nil {
		t.Errorf("a decided review was dropped: %v", err)
	}
}

// deploy-3: the next event of an open PR is a push, so that is where the
// link has to be tried again.
func TestReviewerLink_RetriedOnThePRsNextPush(t *testing.T) {
	database := openTestDB(t)
	ctx := context.Background()
	if _, err := database.Exec(`TRUNCATE "PreviewReview"`); err != nil {
		t.Fatal(err)
	}
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/web", "main", true, 5), seedSvc("alpha", "web"))
	d.DB, d.PreviewDB, d.ReviewBaseURL = database, &recordingPreviewDB{}, "https://review.example.com/r"
	forge := &fakeForge{commentErr: errors.New("502 from the forge")}
	send := func(action string) {
		t.Helper()
		var wire prEvent
		if err := json.Unmarshal(prBody(action, "example/web", "example/web", "feat/x", 8), &wire); err != nil {
			t.Fatal(err)
		}
		pr := wire.neutral()
		pr.Forge = forge
		if err := d.handlePullRequest(ctx, pr); err != nil {
			t.Fatalf("%s: %v", action, err)
		}
	}
	send("opened")
	if len(forge.comments) != 0 {
		t.Fatalf("setup: comments = %q, want the first one to fail", forge.comments)
	}
	forge.commentErr = nil
	for range 3 {
		send("synchronize")
	}
	if len(forge.comments) != 1 {
		t.Errorf("reviewer comments after three pushes = %d, want one link", len(forge.comments))
	}
}

// change-2: an env-group copy of a service (web-staging) mounts that
// environment's addons, so a PR previews the production service only.
func TestPullRequest_DoesNotPreviewAStagingCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	copyOf := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web-staging", kube.LabelEnv: "staging"}},
		Spec: kube.KusoServiceSpec{Project: "alpha", Port: 3000},
	}
	copyEnv := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-staging-staging", Namespace: "kuso",
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web-staging", kube.LabelEnv: "staging"}},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web-staging", Kind: "staging"},
	}
	d := newDispatcher(t, seedProj("alpha", "https://github.com/example/web", "main", true, 5), seedSvc("alpha", "web"),
		typedSeed(kube.GVRServices, "KusoService", copyOf), typedSeed(kube.GVREnvironments, "KusoEnvironment", copyEnv))
	d.PreviewDB = &recordingPreviewDB{}
	var wire prEvent
	if err := json.Unmarshal(prBody("opened", "example/web", "example/web", "feat/x", 8), &wire); err != nil {
		t.Fatal(err)
	}
	pr := wire.neutral()
	pr.Forge = &fakeForge{}
	if err := d.handlePullRequest(ctx, pr); err != nil {
		t.Fatal(err)
	}
	envs, err := d.Kube.ListKusoEnvironmentsByLabels(ctx, "kuso", map[string]string{kube.LabelProject: "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	var previews []string
	for i := range envs {
		if envs[i].Spec.Kind == "preview" {
			previews = append(previews, envs[i].Name)
		}
	}
	if len(previews) != 1 || previews[0] != "alpha-web-pr-8" {
		t.Errorf("previews = %v, want only alpha-web-pr-8", previews)
	}
}
