package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	ghpkg "kuso/server/internal/github"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/verdict"
)

type bumpForge interface {
	MergedBumpPR(ctx context.Context, installationID int64, owner, repo, sha string) (ghpkg.MergedBump, bool, error)
	RevertBumpPR(ctx context.Context, installationID int64, owner, repo string, pr ghpkg.MergedBump, body string) (ghpkg.RevertPR, error)
}

type buildFactsReader interface {
	BuildFacts(ctx context.Context, ns, build string) (builds.BuildFacts, error)
}

// bridgeForge is bumpForge over whatever GitHub App client is loaded now.
type bridgeForge struct{ gh *githubBuildBridge }

func (f bridgeForge) MergedBumpPR(ctx context.Context, inst int64, owner, repo, sha string) (ghpkg.MergedBump, bool, error) {
	return f.gh.cli.Load().MergedBumpPR(ctx, inst, owner, repo, sha)
}

func (f bridgeForge) RevertBumpPR(ctx context.Context, inst int64, owner, repo string, pr ghpkg.MergedBump, body string) (ghpkg.RevertPR, error) {
	return f.gh.cli.Load().RevertBumpPR(ctx, inst, owner, repo, pr, body)
}

// bumpGuard is verdict.Bumps: whether a production deploy is a merged
// Renovate PR, and the revert PR + deps.failing when one regresses. The
// deploy check runs on the leader only, so in-process memory is enough
// to keep it from asking or reverting twice; GitHub's open PRs are the
// check that survives a new leader.
type bumpGuard struct {
	forge  bumpForge
	builds buildFactsReader
	notify verdict.Emitter
	logger *slog.Logger

	mu      sync.Mutex
	origins map[string]bumpOrigin
	// reverts is the revert PR URL per owner/repo#number.
	reverts map[string]string
	// revertMu is held across the GitHub calls so two services of one
	// repo regressing together can't both open a revert.
	revertMu sync.Mutex
}

type bumpOrigin struct {
	pr     ghpkg.MergedBump
	isBump bool
	at     time.Time
}

const (
	// notBumpTTL: GitHub's commit-to-PR index can trail a merge, so a
	// miss is asked again after a while; a hit never changes.
	notBumpTTL     = 10 * time.Minute
	maxBumpOrigins = 512
)

func (b *bumpGuard) Origin(ctx context.Context, e verdict.Env, v db.DeployVerdict) (verdict.BumpPR, bool, error) {
	facts, err := b.builds.BuildFacts(ctx, e.Namespace, v.Build)
	if err != nil {
		return verdict.BumpPR{}, false, fmt.Errorf("read build %s: %w", v.Build, err)
	}
	t := facts.Target
	if !facts.HasTarget || t.Provider != kube.ProviderGitHub || t.SHA == "" {
		return verdict.BumpPR{}, false, nil
	}
	key := t.Owner + "/" + t.Repo + "@" + t.SHA
	b.mu.Lock()
	o, cached := b.origins[key]
	b.mu.Unlock()
	if !cached || (!o.isBump && time.Since(o.at) > notBumpTTL) {
		pr, ok, err := b.forge.MergedBumpPR(ctx, t.InstallationID, t.Owner, t.Repo, t.SHA)
		if err != nil {
			return verdict.BumpPR{}, false, err
		}
		o = bumpOrigin{pr: pr, isBump: ok, at: time.Now()}
		b.mu.Lock()
		if b.origins == nil || len(b.origins) >= maxBumpOrigins {
			b.origins = map[string]bumpOrigin{}
		}
		b.origins[key] = o
		b.mu.Unlock()
	}
	if !o.isBump {
		return verdict.BumpPR{}, false, nil
	}
	return verdict.BumpPR{
		Owner: t.Owner, Repo: t.Repo, InstallationID: t.InstallationID,
		Number: o.pr.Number, Title: o.pr.Title, URL: o.pr.URL, HeadRef: o.pr.HeadRef, NodeID: o.pr.NodeID,
	}, true, nil
}

func (b *bumpGuard) Regressed(ctx context.Context, e verdict.Env, v db.DeployVerdict, pr verdict.BumpPR) {
	safego.Go(b.logger, "bump-revert", func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		b.regressed(ctx, e, v, pr)
	})
}

func (b *bumpGuard) regressed(ctx context.Context, e verdict.Env, v db.DeployVerdict, pr verdict.BumpPR) {
	revertURL, revertErr := b.revert(ctx, e, v, pr)
	if revertErr != nil {
		b.logger.Warn("bump revert PR not opened", "repo", pr.Owner+"/"+pr.Repo, "pr", pr.Number, "err", revertErr)
	}
	if b.notify == nil {
		return
	}
	lines := []string{fmt.Sprintf("PR #%d (%s) merged and its production deploy regressed: %s.", pr.Number, pr.HeadRef, v.Summary)}
	switch v.Guard {
	case verdict.GuardReverted:
		lines = append(lines, "kuso "+v.GuardDetail+".")
	case verdict.GuardHeld, verdict.GuardRevertFailed:
		lines = append(lines, "Not reverted: "+v.GuardDetail+".")
	default:
		lines = append(lines, "Go back with: "+verdict.RollbackCommand(e.Project, e.Service, e.Group, v.Image != v.PreviousImage))
	}
	lines = append(lines, "Bump PR: "+pr.URL)
	links := []notify.EventLink{{Label: "Bump PR", URL: pr.URL}}
	if revertErr != nil {
		lines = append(lines, "Revert PR not opened: "+revertErr.Error())
	} else {
		lines = append(lines, "Revert PR: "+revertURL)
		links = append(links, notify.EventLink{Label: "Revert PR", URL: revertURL})
	}
	body := strings.Join(lines, "\n")
	b.notify.Emit(notify.Event{
		Type: notify.EventDepsFailing, Severity: "error",
		Project: e.Project, Service: e.Service, Env: e.Group,
		URL:         notify.ServiceLink(e.Project, e.Service, "deployments", e.Group),
		Title:       "✗ Dependency bump failing · " + notify.Scope(e.Project, e.Service, e.Group),
		Body:        body,
		Description: body,
		Links:       links,
	})
}

func (b *bumpGuard) revert(ctx context.Context, e verdict.Env, v db.DeployVerdict, pr verdict.BumpPR) (string, error) {
	key := fmt.Sprintf("%s/%s#%d", pr.Owner, pr.Repo, pr.Number)
	b.revertMu.Lock()
	defer b.revertMu.Unlock()
	if u, ok := b.reverts[key]; ok {
		return u, nil
	}
	body := fmt.Sprintf("kuso opened this because the production deploy of #%d regressed on %s: %s.\n\nGuard: %s.",
		pr.Number, notify.Scope(e.Project, e.Service, e.Group), v.Summary, guardLine(v))
	got, err := b.forge.RevertBumpPR(ctx, pr.InstallationID, pr.Owner, pr.Repo,
		ghpkg.MergedBump{Number: pr.Number, Title: pr.Title, URL: pr.URL, HeadRef: pr.HeadRef, NodeID: pr.NodeID}, body)
	if err != nil {
		return "", err
	}
	if b.reverts == nil {
		b.reverts = map[string]string{}
	}
	b.reverts[key] = got.URL
	return got.URL, nil
}

func guardLine(v db.DeployVerdict) string {
	if v.GuardDetail == "" {
		return "did not act"
	}
	return v.GuardDetail
}
