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
	"kuso/server/internal/gitforge"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/safego"
	"kuso/server/internal/verdict"
)

// prReporter is verdict.Reporter: a commit status per verdict and, for a
// pull request's preview, one deploy report comment kept up to date. Each
// step is best-effort; a host or App permission that refuses it is
// skipped and logged.
type prReporter struct {
	gh     *githubBuildBridge
	builds *builds.Service
	kube   *kube.Client
	db     *db.DB
	logger *slog.Logger
	// deps starts a Renovate run once a bump PR's check is green; nil
	// when dependency updates are not configured.
	deps depsTrigger
	// notify receives deps.failing; nil = silent.
	notify verdict.Emitter

	// prs holds a *sync.Mutex per pull request.
	prs sync.Map
}

type depsTrigger interface {
	TriggerRepo(ctx context.Context, owner, repo string)
}

// reactToBump handles a decided verdict on a Renovate bump PR's preview.
// Green starts a targeted Renovate run so it can automerge now instead of
// at the next scheduled one; a regression is reported.
func (r *prReporter) reactToBump(e verdict.Env, v db.DeployVerdict, st builds.CommitStatus) {
	if !e.Preview || !kube.IsBumpBranch(e.HeadRef) {
		return
	}
	switch {
	case bumpCommitState(v) == "success":
		bumpPassed(r.logger, r.notify, e.Project, e.Service, e.HeadRef)
		if r.deps == nil || st.Provider == kube.ProviderGitLab || st.Owner == "" || st.Repo == "" {
			return
		}
		safego.Go(r.logger, "deps-trigger", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			r.deps.TriggerRepo(ctx, st.Owner, st.Repo)
		})
	case v.State == verdict.StateRegressed:
		bumpFailed(r.logger, r.notify, e.HeadRef, bumpPRLink(st, e.PRNumber, e.HeadRef), notify.Event{
			Project: e.Project, Service: e.Service, Env: e.Group,
			URL:   notify.ServiceLink(e.Project, e.Service, "deployments", e.Group),
			Title: "⚠ Bump PR breaks its preview · " + notify.Scope(e.Project, e.Service, e.Group),
			Description: fmt.Sprintf("%s: %s. Production is not affected.",
				strings.TrimPrefix(e.HeadRef, "renovate/"), strings.TrimRight(v.Summary, ".")),
			Body: fmt.Sprintf("PR #%d (%s) regressed its preview: %s.", e.PRNumber, e.HeadRef, v.Summary),
		})
	}
}

func (r *prReporter) Report(ctx context.Context, e verdict.Env, v db.DeployVerdict) {
	if v.Build == "" {
		return
	}
	safego.Go(r.logger, "pr-report", func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		r.report(ctx, e, v)
	})
}

func (r *prReporter) report(ctx context.Context, e verdict.Env, v db.DeployVerdict) {
	facts, err := r.builds.BuildFacts(ctx, e.Namespace, v.Build)
	if err != nil || !facts.HasTarget {
		return
	}
	st := facts.Target
	st.State, st.Description = verdict.CommitState(v.State), clipStatus(v.Summary)
	if kube.IsBumpBranch(e.HeadRef) && bumpCommitState(v) != st.State {
		st.State, st.Description = bumpCommitState(v), clipStatus(v.Summary+"; push to the branch to re-run")
	}
	st.TargetPath = notify.ServiceLink(e.Project, e.Service, "deployments", e.Group)
	if err := r.gh.PostCommitStatus(ctx, st); err != nil {
		r.logger.Info("deploy check commit status not posted", "build", v.Build, "err", err)
	}
	r.reactToBump(e, v, st)
	if v.State == verdict.StateWatching || v.State == verdict.StateBaseline || !e.Preview || e.PRNumber <= 0 {
		return
	}
	defer r.lockPR(st, e.PRNumber)()
	r.updateComment(ctx, e, st)
}

// lockPR takes the pull request's lock and returns its unlock. The services
// of a preview get their verdicts together, and the one comment they share is
// read, rendered and written in several calls: side by side, two of them each
// post one, or the older table lands last.
func (r *prReporter) lockPR(st builds.CommitStatus, number int) func() {
	mu, _ := r.prs.LoadOrStore(fmt.Sprintf("%s %s/%s#%d", st.RepoURL, st.Owner, st.Repo, number), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

func (r *prReporter) updateComment(ctx context.Context, e verdict.Env, st builds.CommitStatus) {
	verdicts, err := r.db.LatestDeployVerdictsForEnv(ctx, e.Project, e.Group)
	if err != nil {
		r.logger.Warn("deploy report: read verdicts", "env", e.Group, "err", err)
		return
	}
	rows := make([]verdict.ReportRow, 0, len(verdicts))
	for _, x := range verdicts {
		row := verdict.ReportRow{Verdict: x}
		if env, err := r.kube.GetKusoEnvironment(ctx, x.Namespace, x.EnvName); err == nil {
			if env.Spec.Host != "" {
				row.PreviewURL = "https://" + env.Spec.Host
			}
			row.ReleaseHook = env.Spec.Release != nil && len(env.Spec.Release.Command) > 0
		}
		if x.Build != "" {
			if f, err := r.builds.BuildFacts(ctx, x.Namespace, x.Build); err == nil {
				row.VulnGate, row.Commit = f.VulnGate, f.Commit
			}
		}
		rows = append(rows, row)
	}
	body := verdict.ReportBody(e.PRNumber, rows)
	switch st.Provider {
	case kube.ProviderGitLab:
		gl, err := gitforge.NewGitLab(st.RepoURL, st.Token)
		if err == nil {
			err = gl.UpsertComment(ctx, e.PRNumber, verdict.ReportMarker, body)
		}
		if err != nil {
			r.logger.Info("deploy report not posted", "env", e.Group, "err", err)
		}
	default:
		c := r.gh.cli.Load()
		if c == nil {
			return
		}
		if err := c.UpsertPRComment(ctx, st.InstallationID, st.Owner, st.Repo, e.PRNumber, verdict.ReportMarker, body); err != nil {
			r.logger.Info("deploy report not posted (the GitHub App may lack issues: write)", "env", e.Group, "err", err)
		}
	}
}

func clipStatus(s string) string {
	if r := []rune(s); len(r) > 140 {
		return string(r[:139]) + "…"
	}
	return s
}

// bumpCommitState is the commit status a verdict posts on a bump branch. A
// check a server restart kept from judging the version fails there: green
// would automerge a bump nothing has judged.
func bumpCommitState(v db.DeployVerdict) string {
	if v.State == verdict.StateInconclusive && verdict.NodeRestarted(v) {
		return "failure"
	}
	return verdict.CommitState(v.State)
}
