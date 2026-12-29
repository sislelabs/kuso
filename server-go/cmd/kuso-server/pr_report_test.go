package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/notify"
	"kuso/server/internal/verdict"
)

type fakeTrigger struct{ calls chan string }

func (f *fakeTrigger) TriggerRepo(_ context.Context, owner, repo string) {
	f.calls <- owner + "/" + repo
}

type fakeEmitter struct {
	mu     sync.Mutex
	events []notify.Event
}

func (f *fakeEmitter) Emit(e notify.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, e)
}

func bumpReporter() (*prReporter, *fakeTrigger, *fakeEmitter) {
	tr, em := &fakeTrigger{calls: make(chan string, 4)}, &fakeEmitter{}
	return &prReporter{logger: slog.New(slog.DiscardHandler), deps: tr, notify: em}, tr, em
}

func prEnv(headRef string) verdict.Env {
	return verdict.Env{Project: "p", Service: "web", Group: "pr-7", Preview: true, PRNumber: 7, HeadRef: headRef}
}

var ghStatus = builds.CommitStatus{Owner: "acme", Repo: "web"}

func TestPRReport_BumpGreenTriggersRenovate(t *testing.T) {
	t.Parallel()
	r, tr, _ := bumpReporter()
	r.reactToBump(prEnv("renovate/lodash-4.x"), db.DeployVerdict{State: verdict.StateHealthy}, ghStatus)
	select {
	case got := <-tr.calls:
		if got != "acme/web" {
			t.Fatalf("triggered %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("renovate not triggered")
	}
}

func TestPRReport_BumpRegressedEmitsFailing(t *testing.T) {
	t.Parallel()
	r, tr, em := bumpReporter()
	r.reactToBump(prEnv("renovate/lodash-4.x"), db.DeployVerdict{State: verdict.StateRegressed, Summary: "5xx up"}, ghStatus)
	if len(em.events) != 1 || em.events[0].Type != notify.EventDepsFailing || !strings.Contains(em.events[0].Body, "#7") {
		t.Fatalf("events: %+v", em.events)
	}
	if len(tr.calls) != 0 {
		t.Fatal("regressed bump triggered a run")
	}
}

func TestPRReport_NonBumpNoTrigger(t *testing.T) {
	t.Parallel()
	r, tr, em := bumpReporter()
	for _, s := range []string{verdict.StateHealthy, verdict.StateRegressed} {
		r.reactToBump(prEnv("feat/x"), db.DeployVerdict{State: s}, ghStatus)
	}
	time.Sleep(50 * time.Millisecond)
	if len(tr.calls) != 0 || len(em.events) != 0 {
		t.Fatalf("non-bump reacted: %d triggers, %+v", len(tr.calls), em.events)
	}
}

func TestPRReport_BumpBaselineNeitherTriggersNorNotifies(t *testing.T) {
	t.Parallel()
	r, tr, em := bumpReporter()
	r.reactToBump(prEnv("renovate/lodash-4.x"), db.DeployVerdict{State: verdict.StateBaseline, Summary: verdict.MissedRolloutSummary}, ghStatus)
	select {
	case got := <-tr.calls:
		t.Fatalf("baseline triggered a run for %q", got)
	case <-time.After(200 * time.Millisecond):
	}
	if len(em.events) != 0 {
		t.Fatalf("baseline emitted %+v", em.events)
	}
}

func TestPRReport_OneReportAtATimePerPR(t *testing.T) {
	t.Parallel()
	r, _, _ := bumpReporter()
	var busy, overlaps int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			defer r.lockPR(ghStatus, 7)()
			if atomic.AddInt32(&busy, 1) > 1 {
				atomic.AddInt32(&overlaps, 1)
			}
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt32(&busy, -1)
		})
	}
	wg.Wait()
	if overlaps > 0 {
		t.Errorf("%d reports for one PR ran side by side", overlaps)
	}
	unlock := r.lockPR(ghStatus, 7)
	defer unlock()
	done := make(chan struct{})
	go func() { r.lockPR(ghStatus, 8)(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("another PR's report had to wait")
	}
}

func TestBumpCommitState_NodeRestartIsNotGreen(t *testing.T) {
	t.Parallel()
	restarted := db.DeployVerdict{State: verdict.StateInconclusive, Signals: []byte(`{"nodeRestarted":true}`)}
	if got := bumpCommitState(restarted); got != "failure" {
		t.Errorf("a check cut short by a node restart posts %q, which would automerge the bump", got)
	}
	quiet := db.DeployVerdict{State: verdict.StateInconclusive, Signals: []byte(`{}`)}
	if got := bumpCommitState(quiet); got != "success" {
		t.Errorf("a check without enough traffic posts %q, want success as before", got)
	}
}
