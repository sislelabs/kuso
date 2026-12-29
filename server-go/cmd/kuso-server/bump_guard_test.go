package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	ghpkg "kuso/server/internal/github"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/verdict"
)

type fakeBumpForge struct {
	mu        sync.Mutex
	lookups   int
	bump      ghpkg.MergedBump
	isBump    bool
	reverts   int
	revertErr error
}

func (f *fakeBumpForge) MergedBumpPR(_ context.Context, inst int64, owner, repo, sha string) (ghpkg.MergedBump, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	if inst != 9 || owner != "acme" || repo != "shop" || sha != "abc123" {
		return ghpkg.MergedBump{}, false, errors.New("wrong target")
	}
	return f.bump, f.isBump, nil
}

func (f *fakeBumpForge) RevertBumpPR(_ context.Context, _ int64, _, _ string, pr ghpkg.MergedBump, body string) (ghpkg.RevertPR, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reverts++
	if f.revertErr != nil {
		return ghpkg.RevertPR{}, f.revertErr
	}
	if pr.NodeID != "PR_kw4" || !strings.Contains(body, "restarted") {
		return ghpkg.RevertPR{}, errors.New("bad revert request")
	}
	return ghpkg.RevertPR{Number: 9, URL: "https://github.com/acme/shop/pull/9"}, nil
}

type fakeFacts struct{}

func (fakeFacts) BuildFacts(context.Context, string, string) (builds.BuildFacts, error) {
	return builds.BuildFacts{HasTarget: true, Target: builds.CommitStatus{Provider: kube.ProviderGitHub, InstallationID: 9, Owner: "acme", Repo: "shop", SHA: "abc123"}}, nil
}

func newBumpGuard(f *fakeBumpForge) (*bumpGuard, *fakeEmitter) {
	em := &fakeEmitter{}
	return &bumpGuard{forge: f, builds: fakeFacts{}, notify: em, logger: slog.New(slog.DiscardHandler)}, em
}

var prodEnv = verdict.Env{Namespace: "kuso", Project: "shop", Service: "web", Group: "production"}

func TestBumpGuardOriginCachesTheLookup(t *testing.T) {
	t.Parallel()
	f := &fakeBumpForge{bump: ghpkg.MergedBump{Number: 4, Title: "Update next", NodeID: "PR_kw4"}, isBump: true}
	g, _ := newBumpGuard(f)
	for range 2 {
		pr, ok, err := g.Origin(context.Background(), prodEnv, db.DeployVerdict{Build: "b2"})
		if err != nil || !ok || pr.Number != 4 || pr.Owner != "acme" || pr.Repo != "shop" || pr.InstallationID != 9 || pr.NodeID != "PR_kw4" {
			t.Fatalf("Origin = %+v %v %v", pr, ok, err)
		}
	}
	if f.lookups != 1 {
		t.Fatalf("lookups = %d, want 1", f.lookups)
	}
}

func TestBumpGuardRegressedOpensOneRevertAndEmitsFailing(t *testing.T) {
	t.Parallel()
	f := &fakeBumpForge{}
	g, em := newBumpGuard(f)
	pr := verdict.BumpPR{Owner: "acme", Repo: "shop", InstallationID: 9, Number: 4, Title: "Update next", URL: "https://github.com/acme/shop/pull/4", HeadRef: "renovate/next-15.x", NodeID: "PR_kw4"}
	v := db.DeployVerdict{State: verdict.StateRegressed, Summary: "the new version restarted 2 times", Guard: verdict.GuardReverted, GuardDetail: "went back to build b1"}
	g.regressed(context.Background(), prodEnv, v, pr)
	g.regressed(context.Background(), prodEnv, v, pr)
	if f.reverts != 1 {
		t.Fatalf("revert requests = %d, want 1", f.reverts)
	}
	if len(em.events) != 2 {
		t.Fatalf("events %d, want deps.failing per regression", len(em.events))
	}
	ev := em.events[1]
	if ev.Type != notify.EventDepsFailing || ev.Severity != "error" {
		t.Fatalf("event %+v", ev)
	}
	for _, want := range []string{"https://github.com/acme/shop/pull/4", "https://github.com/acme/shop/pull/9", "went back to build b1", "restarted 2 times"} {
		if !strings.Contains(ev.Body, want) {
			t.Errorf("body %q lacks %q", ev.Body, want)
		}
	}
}

func TestBumpGuardRegressedRevertFailureStillEmits(t *testing.T) {
	t.Parallel()
	f := &fakeBumpForge{revertErr: errors.New("merge conflict")}
	g, em := newBumpGuard(f)
	pr := verdict.BumpPR{Owner: "acme", Repo: "shop", InstallationID: 9, Number: 4, Title: "Update next", URL: "u4", NodeID: "PR_kw4"}
	v := db.DeployVerdict{State: verdict.StateRegressed, Summary: "5xx up", Guard: verdict.GuardHeld, GuardDetail: "the release hook ran; go back by hand: kuso build rollback shop web --previous"}
	g.regressed(context.Background(), prodEnv, v, pr)
	if len(em.events) != 1 || !strings.Contains(em.events[0].Body, "merge conflict") || !strings.Contains(em.events[0].Body, "kuso build rollback shop web --previous") {
		t.Fatalf("events %+v", em.events)
	}
	g.regressed(context.Background(), prodEnv, v, pr)
	if f.reverts != 2 {
		t.Fatalf("a failed revert was not retried: reverts=%d", f.reverts)
	}
}
