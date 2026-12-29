package builds

import (
	"context"
	"slices"
	"sync"
	"testing"

	"kuso/server/internal/kube"
)

func bumpBuildCheck(name, phase string) *kube.KusoBuild {
	b := githubBuild(name, "renovate/react-19.x", phase, map[string]string{annCommitStatusContext: BuildCheckContext("web")})
	b.Spec.DryRun = true
	return b
}

type buildCheckRecorder struct {
	mu  sync.Mutex
	got []BuildCheckResult
}

func (r *buildCheckRecorder) record(res BuildCheckResult) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, res)
}

func (r *buildCheckRecorder) snapshot() []BuildCheckResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]BuildCheckResult(nil), r.got...)
}

func TestBuildCheck_StatusesAndHook(t *testing.T) {
	t.Parallel()
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedBuild(bumpBuildCheck("b1", "running")),
	)
	rep := &fakeStatusReporter{}
	hook := &buildCheckRecorder{}
	p := &Poller{Svc: svc, CommitStatuses: rep, OnBuildCheck: hook.record}

	syncOnce(t, p)
	if got := hook.snapshot(); len(got) != 0 {
		t.Fatalf("hook fired while building: %+v", got)
	}
	setPhase(t, svc, "b1", "succeeded", nil)
	syncOnce(t, p)
	syncOnce(t, p)

	posts := rep.snapshot()
	if len(posts) != 2 {
		t.Fatalf("posts = %+v, want pending then success", posts)
	}
	for _, s := range posts {
		if s.Context != "kuso/web build check" {
			t.Errorf("context %q, want the pinned build check", s.Context)
		}
	}
	if posts[0].State != "pending" || posts[0].Description != BuildCheckPendingDescription {
		t.Errorf("first post %q/%q", posts[0].State, posts[0].Description)
	}
	if posts[1].State != "success" || posts[1].Description != "Builds with the bump" {
		t.Errorf("second post %q/%q", posts[1].State, posts[1].Description)
	}
	got := hook.snapshot()
	if len(got) != 1 {
		t.Fatalf("hook calls = %+v, want one", got)
	}
	if r := got[0]; r.Project != "shop" || r.Service != "web" || r.Branch != "renovate/react-19.x" ||
		r.Status.State != "success" || r.Status.Owner != "acme" || r.Status.Repo != "shop" {
		t.Errorf("hook result = %+v", r)
	}
}

func TestBuildCheck_FailureFiresHook(t *testing.T) {
	t.Parallel()
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedBuild(bumpBuildCheck("b1", "failed")),
	)
	hook := &buildCheckRecorder{}
	p := &Poller{Svc: svc, CommitStatuses: &fakeStatusReporter{}, OnBuildCheck: hook.record}
	syncOnce(t, p)
	if got := hook.snapshot(); len(got) != 1 || got[0].Status.State != "failure" {
		t.Fatalf("hook calls = %+v, want one failure", got)
	}
}

func TestBuildCheck_OtherBuildsDontFireHook(t *testing.T) {
	t.Parallel()
	preview := githubBuild("preview", "renovate/react-19.x", "succeeded", nil)
	dryRun := githubBuild("dry", "main", "succeeded", nil)
	dryRun.Spec.DryRun = true
	cancelled := bumpBuildCheck("cancelled", "cancelled")
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedBuild(preview), seedBuild(dryRun), seedBuild(cancelled),
	)
	hook := &buildCheckRecorder{}
	p := &Poller{Svc: svc, CommitStatuses: &fakeStatusReporter{}, OnBuildCheck: hook.record}
	syncOnce(t, p)
	if got := hook.snapshot(); len(got) != 0 {
		t.Fatalf("hook calls = %+v, want none", got)
	}
}

func TestBuildCheck_HookCarriesMajor(t *testing.T) {
	t.Parallel()
	b := bumpBuildCheck("b1", "succeeded")
	b.Annotations[annBumpMajor] = "true"
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedBuild(b),
	)
	hook := &buildCheckRecorder{}
	p := &Poller{Svc: svc, CommitStatuses: &fakeStatusReporter{}, OnBuildCheck: hook.record}
	syncOnce(t, p)
	if got := hook.snapshot(); len(got) != 1 || !got[0].Major {
		t.Fatalf("hook calls = %+v, want one major result", got)
	}
}

func TestBuildCheck_EmitsNoNotifications(t *testing.T) {
	t.Parallel()
	plain := githubBuild("dry", "feature", "running", nil)
	plain.Spec.DryRun = true
	svc := fakeService(t,
		seedProject("shop", "main", "https://github.com/acme/shop", 42),
		seedProductionEnv("shop", "web"),
		seedBuild(bumpBuildCheck("ok", "running")),
		seedBuild(bumpBuildCheck("bad", "running")),
		seedBuild(plain),
	)
	em := &recordingEmitter{}
	p := &Poller{Svc: svc, Notifier: em}
	ctx := context.Background()
	if err := p.markSucceeded(ctx, "kuso", bumpBuildCheck("ok", "running")); err != nil {
		t.Fatal(err)
	}
	if err := p.markFailed(ctx, "kuso", bumpBuildCheck("bad", "running"), "npm ci exited 1"); err != nil {
		t.Fatal(err)
	}
	if got := em.types(); len(got) != 0 {
		t.Fatalf("bump build checks emitted %v, want nothing", got)
	}
	if err := p.markSucceeded(ctx, "kuso", plain); err != nil {
		t.Fatal(err)
	}
	if got := em.types(); !slices.Equal(got, []string{eventBuildSucceeded}) {
		t.Fatalf("a manual dry run emitted %v, want only %s", got, eventBuildSucceeded)
	}
}

func TestBuildCheck_ArchivedAsCheck(t *testing.T) {
	t.Parallel()
	arch := &captureArchiver{}
	p := &Poller{LogArchive: arch}
	p.archiveRecord(context.Background(), bumpBuildCheck("b1", "failed"), "failed")
	if !arch.rec.BuildCheck {
		t.Error("bump check archived as a deploy")
	}
	manual := bumpBuildCheck("b2", "failed")
	manual.Spec.DryRun = false
	p.archiveRecord(context.Background(), manual, "failed")
	if arch.rec.BuildCheck {
		t.Error("deployable build archived as a check")
	}
}
