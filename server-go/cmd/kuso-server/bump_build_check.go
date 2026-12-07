package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/verdict"
)

// bumpBuildChecks reacts to a bump PR's build check like prReporter does
// to its deploy check: green starts a Renovate run for the repo, red
// sends deps.failing. The build poller and the deps worker run under
// different leases, so the worker is handed over when it starts.
type bumpBuildChecks struct {
	logger *slog.Logger
	// notify receives deps.failing; nil = silent.
	notify verdict.Emitter

	mu   sync.Mutex
	deps depsTrigger
}

// setDeps sets the worker green checks trigger.
func (b *bumpBuildChecks) setDeps(d depsTrigger) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deps = d
}

// clearDeps drops d once its lease ended, unless a newer tenure already
// replaced it.
func (b *bumpBuildChecks) clearDeps(d depsTrigger) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deps == d {
		b.deps = nil
	}
}

func (b *bumpBuildChecks) react(r builds.BuildCheckResult) {
	switch r.Status.State {
	case "success":
		b.mu.Lock()
		d := b.deps
		b.mu.Unlock()
		if d == nil || r.Status.Provider == kube.ProviderGitLab || r.Status.Owner == "" || r.Status.Repo == "" {
			return
		}
		safego.Go(b.logger, "deps-trigger", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			d.TriggerRepo(ctx, r.Status.Owner, r.Status.Repo)
		})
	case "failure":
		if b.notify == nil {
			return
		}
		b.notify.Emit(notify.Event{
			Type: notify.EventDepsFailing, Severity: "error",
			Project: r.Project, Service: r.Service,
			URL:   notify.ServiceLink(r.Project, r.Service, "deployments", ""),
			Title: fmt.Sprintf("✗ Dependency bump failing · %s", notify.Scope(r.Project, r.Service, "")),
			Body:  fmt.Sprintf("%s doesn't build: %s.", r.Branch, r.Status.Description),
		})
	}
}
