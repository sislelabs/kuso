package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/notify"
)

func buildCheckResult(state string) builds.BuildCheckResult {
	return builds.BuildCheckResult{
		Project: "p", Service: "web", Branch: "renovate/lodash-4.x", Build: "p-web-abc",
		Status: builds.CommitStatus{Owner: "acme", Repo: "web", State: state, Description: "Build failed: tsc"},
	}
}

func TestBumpBuildChecks_GreenTriggersRenovate(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

type fakeFeed struct {
	fakeEmitter
	open []db.NotificationEvent
}

func (f *fakeFeed) OpenEvents(context.Context, ...notify.EventType) ([]db.NotificationEvent, error) {
	return f.open, nil
}

func (f *fakeFeed) EmitIfOpen(_ context.Context, _ notify.EventType, ends func(db.NotificationEvent) bool, e notify.Event) error {
	if slices.ContainsFunc(f.open, ends) {
		f.Emit(e)
	}
	return nil
}

// Renovate rebases a broken branch again and again: one warning, then
// silence until the branch is green.
func TestBumpBuildChecks_WarnsOncePerBranch(t *testing.T) {
	t.Parallel()
	feed := &fakeFeed{}
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler), notify: feed}
	red := buildCheckResult("failure")
	red.Status.Description = `Build failed: process "/bin/sh -c npm ci" did not complete successfully: exit code: 1`
	r.react(red)
	if len(feed.events) != 1 {
		t.Fatalf("events: %+v", feed.events)
	}
	e := feed.events[0]
	if e.Severity != "warn" || e.Description != "lodash-4.x: npm ci failed. Production is not affected." ||
		e.Links[0].URL != "https://github.com/acme/web/pulls?q=is%3Apr+head%3Arenovate%2Flodash-4.x" {
		t.Errorf("card: %+v", e)
	}
	// An open row from before branches were recorded counts too.
	for _, row := range []db.NotificationEvent{
		{Project: "p", Service: "web", Extra: e.Extra},
		{Project: "p", Service: "web", Body: e.Body},
	} {
		feed.events, feed.open = nil, []db.NotificationEvent{row}
		r.react(red)
		if len(feed.events) != 0 {
			t.Fatalf("a second failure of the branch emitted %+v", feed.events)
		}
		green := buildCheckResult("success")
		green.Major = true
		r.react(green)
		if len(feed.events) != 1 || feed.events[0].Extra["state"] != "resolved" || feed.events[0].Extra["branch"] != green.Branch {
			t.Fatalf("green build did not close the warning: %+v", feed.events)
		}
	}
}

// The poller and the deps worker can be led by different replicas; a green
// check there queues the run on the Kuso CR for the worker's leader.
func TestBumpBuildChecks_GreenWithoutLocalWorkerQueuesRun(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	r := &bumpBuildChecks{logger: slog.New(slog.DiscardHandler)}
	r.react(buildCheckResult("success"))
	r.react(buildCheckResult("failure"))
}

// Build-checked repos never automerge majors, so a green one must not
// re-run Renovate, locally or through the Kuso CR.
func TestBumpBuildChecks_GreenMajorTriggersNothing(t *testing.T) {
	t.Parallel()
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
