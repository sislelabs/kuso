package main

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/notify"
)

func buildCheckResult(state string) builds.BuildCheckResult {
	return builds.BuildCheckResult{
		Project: "p", Service: "web", Branch: "renovate/lodash-4.x", Build: "p-web-abc",
		Status: builds.CommitStatus{Owner: "acme", Repo: "web", State: state, Description: "Build failed: tsc"},
	}
}

func TestBumpBuildChecks_GreenTriggersRenovate(t *testing.T) {
	tr, em := &fakeTrigger{calls: make(chan string, 4)}, &fakeEmitter{}
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler), notify: em}
	r.setDeps(tr)
	r.react(buildCheckResult("success"))
	select {
	case got := <-tr.calls:
		if got != "acme/web" {
			t.Fatalf("triggered %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("renovate not triggered")
	}
	if len(em.events) != 0 {
		t.Fatalf("green build check emitted %+v", em.events)
	}
}

func TestBumpBuildChecks_RedEmitsFailing(t *testing.T) {
	tr, em := &fakeTrigger{calls: make(chan string, 4)}, &fakeEmitter{}
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler), notify: em}
	r.setDeps(tr)
	r.react(buildCheckResult("failure"))
	if len(em.events) != 1 || em.events[0].Type != notify.EventDepsFailing ||
		!strings.Contains(em.events[0].Body, "renovate/lodash-4.x") || !strings.Contains(em.events[0].Body, "Build failed: tsc") ||
		!strings.HasSuffix(em.events[0].URL, "&build=p-web-abc") {
		t.Fatalf("events: %+v", em.events)
	}
	select {
	case got := <-tr.calls:
		t.Fatalf("red build check triggered %q", got)
	case <-time.After(100 * time.Millisecond):
	}
}

// The poller and the deps worker can be led by different replicas; a green
// check there queues the run on the Kuso CR for the worker's leader.
func TestBumpBuildChecks_GreenWithoutLocalWorkerQueuesRun(t *testing.T) {
	got := make(chan string, 1)
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler), requestRun: func(_ context.Context, project, service string) error {
		got <- project + "/" + service
		return nil
	}}
	r.react(buildCheckResult("success"))
	select {
	case v := <-got:
		if v != "p/web" {
			t.Fatalf("queued %q", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no run queued")
	}
}

func TestBumpBuildChecks_NoDepsWorker(t *testing.T) {
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler)}
	r.react(buildCheckResult("success"))
	r.react(buildCheckResult("failure"))
}

// Build-checked repos never automerge majors, so a green one must not
// re-run Renovate, locally or through the Kuso CR.
func TestBumpBuildChecks_GreenMajorTriggersNothing(t *testing.T) {
	tr := &fakeTrigger{calls: make(chan string, 4)}
	queued := make(chan string, 1)
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler), requestRun: func(_ context.Context, project, service string) error {
		queued <- project + "/" + service
		return nil
	}}
	major := buildCheckResult("success")
	major.Major = true
	r.react(major)
	r.setDeps(tr)
	r.react(major)
	select {
	case got := <-tr.calls:
		t.Fatalf("green major triggered %q", got)
	case got := <-queued:
		t.Fatalf("green major queued %q", got)
	case <-time.After(200 * time.Millisecond):
	}
}
