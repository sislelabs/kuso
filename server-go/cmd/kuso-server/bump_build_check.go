package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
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
	// requestRun queues a scoped run on the Kuso CR when this replica
	// doesn't lead the deps worker (deps.RequestRun); nil = drop it.
	requestRun func(ctx context.Context, project, service string) error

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
		bumpPassed(b.logger, b.notify, r.Project, r.Service, r.Branch)
		b.mu.Lock()
		d := b.deps
		b.mu.Unlock()
		// A repo with unpreviewed services automerges minors at most, so a
		// green major merges nothing; re-running Renovate on every rebase of
		// one only churns.
		if r.Major || r.Status.Provider == kube.ProviderGitLab || r.Status.Owner == "" || r.Status.Repo == "" {
			return
		}
		if d == nil && b.requestRun == nil {
			return
		}
		safego.Go(b.logger, "deps-trigger", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			if d != nil {
				d.TriggerRepo(ctx, r.Status.Owner, r.Status.Repo)
				return
			}
			if err := b.requestRun(ctx, r.Project, r.Service); err != nil {
				b.logger.Warn("bump build check: queue renovate run", "project", r.Project, "service", r.Service, "err", err)
			}
		})
	case "failure":
		bumpFailed(b.logger, b.notify, r.Branch, bumpPRLink(r.Status, 0, r.Branch), notify.Event{
			Project: r.Project, Service: r.Service,
			URL:   notify.ServiceLink(r.Project, r.Service, "deployments", ""),
			Title: "⚠ Bump PR doesn't build · " + notify.Scope(r.Project, r.Service, ""),
			Description: fmt.Sprintf("%s: %s. Production is not affected.",
				strings.TrimPrefix(r.Branch, "renovate/"), buildFailure(r.Status.Description)),
			Body: fmt.Sprintf("%s doesn't build: %s.", r.Branch, r.Status.Description),
		})
	}
}

// bumpFeed is the part of notify.Dispatcher that knows what is still open.
type bumpFeed interface {
	OpenEvents(ctx context.Context, types ...notify.EventType) ([]db.NotificationEvent, error)
	EmitIfOpen(ctx context.Context, opener notify.EventType, ends func(db.NotificationEvent) bool, e notify.Event) error
}

// sameBump matches the open deps.failing rows of one bump branch. Rows from
// before v0.58 name the branch only in the body.
func sameBump(project, service, branch string) func(db.NotificationEvent) bool {
	return func(r db.NotificationEvent) bool {
		return r.Project == project && r.Service == service &&
			(r.Extra["branch"] == branch || strings.HasPrefix(r.Body, branch+" doesn't build: "))
	}
}

// bumpFailed sends deps.failing for a bump branch, once until it is green:
// Renovate rebases a broken branch again and again. It is a warning, since a
// broken bump PR changes nothing that runs.
func bumpFailed(logger *slog.Logger, em verdict.Emitter, branch, prURL string, e notify.Event) {
	if em == nil {
		return
	}
	if f, ok := em.(bumpFeed); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		open, err := f.OpenEvents(ctx, notify.EventDepsFailing)
		if err != nil {
			logger.Warn("bump check: read open alerts", "err", err)
		}
		same := sameBump(e.Project, e.Service, branch)
		for _, r := range open {
			if same(r) {
				return
			}
		}
	}
	e.Type, e.Severity = notify.EventDepsFailing, "warn"
	e.Extra = map[string]string{"branch": branch}
	if prURL != "" {
		e.Links = []notify.EventLink{{Label: "Pull request", URL: prURL}, {Label: "Deployments", URL: e.URL}}
	}
	em.Emit(e)
}

// bumpPassed closes an open bumpFailed of the branch.
func bumpPassed(logger *slog.Logger, em verdict.Emitter, project, service, branch string) {
	f, ok := em.(bumpFeed)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	msg := strings.TrimPrefix(branch, "renovate/") + " works now."
	if err := f.EmitIfOpen(ctx, notify.EventDepsFailing, sameBump(project, service, branch), notify.Event{
		Type: notify.EventDepsFailing, Severity: "info",
		Project: project, Service: service,
		URL:         notify.ServiceLink(project, service, "deployments", ""),
		Title:       "✓ Bump PR is green · " + notify.Scope(project, service, ""),
		Description: msg,
		Body:        msg,
		Extra:       map[string]string{"state": "resolved", "branch": branch},
	}); err != nil {
		logger.Warn("bump check: close alert", "project", project, "service", service, "err", err)
	}
}

// bumpPRLink is the bump's pull request, by number or else by branch; ""
// when the repo is unknown.
func bumpPRLink(st builds.CommitStatus, number int, branch string) string {
	if st.Provider == kube.ProviderGitLab {
		repo := strings.TrimSuffix(strings.TrimSuffix(st.RepoURL, "/"), ".git")
		switch {
		case !strings.HasPrefix(repo, "https://"):
			return ""
		case number > 0:
			return fmt.Sprintf("%s/-/merge_requests/%d", repo, number)
		}
		return repo + "/-/merge_requests?state=all&source_branch=" + url.QueryEscape(branch)
	}
	if st.Owner == "" || st.Repo == "" {
		return ""
	}
	repo := "https://github.com/" + st.Owner + "/" + st.Repo
	if number > 0 {
		return fmt.Sprintf("%s/pull/%d", repo, number)
	}
	return repo + "/pulls?q=" + url.QueryEscape("is:pr head:"+branch)
}

var buildStepRe = regexp.MustCompile(`process "/bin/sh -c ([^"…]+)`)

// buildFailure shortens a build's failed commit status to the command that
// broke, or to its reason.
func buildFailure(desc string) string {
	if m := buildStepRe.FindStringSubmatch(desc); m != nil {
		return strings.TrimSpace(m[1]) + " failed"
	}
	return strings.TrimRight(strings.TrimPrefix(desc, "Build failed: "), ".")
}
