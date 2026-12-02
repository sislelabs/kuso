package github

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// hookForge is a fakeForge whose Confirm stands in for the host's API.
type hookForge struct {
	fakeForge
	confirm func(pr *PullRequestEvent) error
}

func (h *hookForge) Confirm(_ context.Context, pr *PullRequestEvent) error {
	if h.confirm == nil {
		return nil
	}
	return h.confirm(pr)
}

const glRepo = "https://gitlab.example.com/group/app.git"

func glPR(action string) *PullRequestEvent {
	return &PullRequestEvent{
		Action: action, Number: 4, Repo: "gitlab.example.com/group/app", RepoID: "gitlab.example.com/group/app",
		HeadRef: "feat", HeadSHA: sha40, BaseRef: "main", Author: "dev",
	}
}

// runHookPR dispatches and waits for the background run to finish.
func runHookPR(t *testing.T, d *Dispatcher, project, service string, pr *PullRequestEvent, f *hookForge) error {
	t.Helper()
	var gotURL string
	err := d.DispatchHookPullRequest(context.Background(), project, service, pr, func(repoURL, _ string) (HookForge, error) {
		gotURL = repoURL
		return f, nil
	})
	if err != nil {
		return err
	}
	done := make(chan struct{})
	d.serial.submit("pr:"+strings.ToLower(pr.Repo)+"#"+strconv.Itoa(pr.Number), func() { close(done) })
	<-done
	if gotURL != glRepo {
		t.Errorf("host client built for %q, want the service's repo", gotURL)
	}
	return nil
}

func TestHookPullRequest_GitLabMergeRequestPreviewsOnlyTheHookProject(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t,
		seedPreviewProj("gl", glRepo, kube.KusoPreviewsSpec{}),
		seedSvc("gl", "web"),
		seedPreviewProj("other", glRepo, kube.KusoPreviewsSpec{}),
		seedSvc("other", "web"),
	)
	f := &hookForge{}
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionOpened), f); err != nil {
		t.Fatal(err)
	}
	if !envExists(d, "gl-web-pr-4") {
		t.Fatal("merge request got no preview")
	}
	if envExists(d, "other-web-pr-4") {
		t.Fatal("a hook previewed another project on the same repo")
	}
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionClosed), f); err != nil {
		t.Fatal(err)
	}
	if e, err := d.Kube.GetKusoEnvironment(context.Background(), "kuso", "gl-web-pr-4"); err == nil && e.DeletionTimestamp == nil {
		t.Fatal("closed merge request kept its preview")
	}
}

func TestHookPullRequest_RefusesAnotherRepo(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, seedPreviewProj("gl", glRepo, kube.KusoPreviewsSpec{}), seedSvc("gl", "web"))
	pr := glPR(PRActionOpened)
	pr.RepoID, pr.Repo = "gitlab.example.com/group/evil", "gitlab.example.com/group/evil"
	err := d.DispatchHookPullRequest(context.Background(), "gl", "web", pr, func(string, string) (HookForge, error) {
		t.Fatal("no host client for a foreign repo")
		return nil, nil
	})
	if !errors.Is(err, ErrHookSkipped) {
		t.Fatalf("err = %v, want ErrHookSkipped", err)
	}
}

// The host's API, not the payload, decides fork and trust: an untrusted
// fork gets no preview unless the project allows fork previews.
func TestHookPullRequest_ForkGateUsesTheConfirmedRequest(t *testing.T) {
	t.Parallel()
	d := newDispatcher(t, seedPreviewProj("gl", glRepo, kube.KusoPreviewsSpec{}), seedSvc("gl", "web"))
	f := &hookForge{confirm: func(pr *PullRequestEvent) error {
		pr.Fork, pr.AuthorTrusted = true, false
		return nil
	}}
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionOpened), f); err != nil {
		t.Fatal(err)
	}
	if envExists(d, "gl-web-pr-4") {
		t.Fatal("untrusted fork merge request got a preview")
	}
	f.confirm = func(*PullRequestEvent) error { return errors.New("404 Not Found") }
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionOpened), f); err != nil {
		t.Fatal(err)
	}
	if envExists(d, "gl-web-pr-4") {
		t.Fatal("unconfirmed merge request got a preview")
	}
}

// Reports (refused-preview status, comment) go to the hook's host, not
// through the GitHub App.
func TestHookPullRequest_ReportsThroughTheHost(t *testing.T) {
	t.Parallel()
	d := newDispatcherNoStaging(t, seedPreviewProj("gl", glRepo, kube.KusoPreviewsSpec{}), seedSvc("gl", "web"))
	f := &hookForge{}
	if err := runHookPR(t, d, "gl", "web", glPR(PRActionOpened), f); err != nil {
		t.Fatal(err)
	}
	if len(f.statuses) != 1 || f.statuses[0].Context != previewStatusContext || len(f.comments) != 1 {
		t.Fatalf("statuses=%+v comments=%d", f.statuses, len(f.comments))
	}
}
