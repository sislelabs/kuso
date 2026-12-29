package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/builds"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/releaserun"
	"kuso/server/internal/runs"
)

// closeReleaseFailure ends the open "Release failed" of an env whose image
// was deployed after all. No build runs for it, so nothing else would.
func closeReleaseFailure(ctx context.Context, d *notify.Dispatcher, env *kube.KusoEnvironment, logger *slog.Logger) {
	project, short, group := env.Spec.Project, strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-"), env.Labels[kube.LabelEnv]
	msg := "The release hook succeeded and the new image is deployed."
	err := d.EmitIfOpen(ctx, notify.EventBuildFailed, func(o db.NotificationEvent) bool {
		return o.Project == project && o.Service == short && slices.Contains(o.FailedEnvs(), group)
	}, notify.Event{
		Type: notify.EventBuildSucceeded, Severity: "info", Project: project, Service: short, Env: group,
		Title: "✓ Deployed · " + notify.Scope(project, short, group), Description: msg, Body: msg,
		URL: notify.ServiceLink(project, short, "deployments", group),
	})
	if err != nil {
		logger.Warn("close release failure", "env", env.Name, "err", err)
	}
}

// notifyAdapter satisfies builds.EventEmitter by forwarding to the
// notify.Dispatcher. Lives here because builds/ shouldn't import
// notify/ (would create a layering surprise: domain code → infra).
type notifyAdapter struct{ d *notify.Dispatcher }

func (a notifyAdapter) Emit(e builds.EventEnvelope) {
	fields := make([]notify.EnvelopeField, 0, len(e.Fields))
	for _, f := range e.Fields {
		fields = append(fields, notify.EnvelopeField{Name: f.Name, Value: f.Value, Inline: f.Inline})
	}
	links := make([]notify.EventLink, 0, len(e.Links))
	for _, l := range e.Links {
		links = append(links, notify.EventLink{Label: l.Label, URL: l.URL})
	}
	a.d.EmitEnvelope(notify.EmitEnvelope{
		Type:           e.Type,
		Title:          e.Title,
		Body:           e.Body,
		Project:        e.Project,
		Service:        e.Service,
		URL:            e.URL,
		Severity:       e.Severity,
		Extra:          e.Extra,
		Description:    e.Description,
		LogTail:        e.LogTail,
		DurationMs:     e.DurationMs,
		Fields:         fields,
		Footer:         e.Footer,
		Env:            e.Env,
		Links:          links,
		Classification: e.Classification,
	})
}

// buildArchiveAdapter satisfies builds.LogArchiver by delegating to the
// DB. SaveBuildLog passes through; SaveBuildRecord converts the
// builds-package record shape to db.BuildRecord (the two packages can't
// share the type without a dependency cycle).
type buildArchiveAdapter struct{ d *db.DB }

func (a buildArchiveAdapter) SaveBuildLog(ctx context.Context, buildName, project, service, phase, logs string) error {
	return a.d.SaveBuildLog(ctx, buildName, project, service, phase, logs)
}

func (a buildArchiveAdapter) SaveBuildRecord(ctx context.Context, r builds.BuildArchiveRecord) error {
	return a.d.SaveBuildRecord(ctx, db.BuildRecord{
		BuildName:       r.BuildName,
		Project:         r.Project,
		Service:         r.Service,
		Branch:          r.Branch,
		CommitSha:       r.CommitSha,
		CommitMessage:   r.CommitMessage,
		ImageTag:        r.ImageTag,
		Status:          r.Status,
		StartedAt:       r.StartedAt,
		FinishedAt:      r.FinishedAt,
		TriggeredBy:     r.TriggeredBy,
		TriggeredByUser: r.TriggeredByUser,
		ErrorMessage:    r.ErrorMessage,
		PreviewEnv:      r.PreviewEnv,
		PreviewPR:       r.PreviewPR,
		TargetEnv:       r.TargetEnv,
		BuildCheck:      &r.BuildCheck,
	})
}

// imageRecordsAdapter projects db.ArchivedImage rows to the builds
// package shape so the image-retention sweep spans CR-gone builds.
type imageRecordsAdapter struct{ d *db.DB }

func (a imageRecordsAdapter) ListArchivedImages(ctx context.Context, _ string) ([]builds.ArchivedImageRecord, error) {
	// BuildRecord has no namespace column, so the rows can't be filtered
	// here — SweepImagesPastWindow scopes them to the swept namespace's
	// projects instead (see nsProjects there). Returning everything and
	// filtering namespace-side is what keeps a project in namespace A from
	// having its live image untagged by a sweep of namespace B.
	//
	// This previously carried a "one kuso namespace today" comment, which
	// stopped being true when per-project namespaces shipped.
	rows, err := a.d.ListArchivedImages(ctx, "")
	if err != nil {
		return nil, err
	}
	out := make([]builds.ArchivedImageRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, builds.ArchivedImageRecord{
			BuildName: r.BuildName, Project: r.Project, Service: r.Service,
			ImageTag: r.ImageTag, Status: r.Status, CreatedAt: r.CreatedAt,
			Branch: r.Branch, PreviewEnv: r.PreviewEnv, TargetEnv: r.TargetEnv, BuildCheck: r.BuildCheck,
		})
	}
	return out, nil
}

func (a imageRecordsAdapter) ClearImageTag(ctx context.Context, project, buildName string) error {
	return a.d.ClearImageTag(ctx, project, buildName)
}

// buildRecordLookupAdapter satisfies builds.BuildRecordLookup for the
// rollback fallback, reconstructing the image repo from the canonical
// "<RegistryHost>/<project>/<service>" convention.
type buildRecordLookupAdapter struct{ d *db.DB }

func (a buildRecordLookupAdapter) GetBuildImage(ctx context.Context, project, buildName string) (builds.ArchivedBuildImage, bool, error) {
	svc, tag, phase, ok, err := a.d.GetBuildImage(ctx, project, buildName)
	if err != nil || !ok {
		return builds.ArchivedBuildImage{}, ok, err
	}
	p, err := a.d.GetBuildProvenance(ctx, project, buildName)
	if err != nil {
		return builds.ArchivedBuildImage{}, false, err
	}
	return builds.ArchivedBuildImage{
		Repo: fmt.Sprintf("%s/%s/%s", builds.RegistryHost, project, svc), Tag: tag, Phase: phase,
		Branch: p.Branch, PreviewEnv: p.PreviewEnv, PreviewPR: p.PreviewPR, TargetEnv: p.TargetEnv,
	}, true, nil
}

// runsNotifyAdapter satisfies runs.EventEmitter by mapping the
// kind/project/service tuple to the right notify.RunStarted/
// RunSucceeded/RunFailed helper and dispatching via the same
// Dispatcher.Emit path the build adapter uses.
type runsNotifyAdapter struct {
	d      *notify.Dispatcher
	logger *slog.Logger
}

func (a runsNotifyAdapter) Emit(e runs.RunEvent) error {
	var ev notify.Event
	switch e.Kind {
	case "started":
		ev = notify.RunStarted(e.Project, e.Service, e.RunName, e.Command, e.UserName)
	case "succeeded":
		ev = notify.RunSucceeded(e.Project, e.Service, e.RunName, e.Command, e.UserName, e.DurationMs)
	case "failed":
		ev = notify.RunFailed(e.Project, e.Service, e.Env, e.RunName, e.Command, e.UserName, e.Message, e.DurationMs)
	case "sandbox-expired":
		ev = notify.SandboxExpired(e.Project, e.Service, e.Env, e.RunName, e.UserName)
	default:
		return nil
	}
	ev.Env = e.Env
	if e.Kind == "succeeded" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := a.d.CloseMistypedRuns(ctx, &ev); err != nil {
			a.logger.Warn("look for the failed runs this one corrects", "run", e.RunName, "err", err)
		}
	}
	if e.Kind == "succeeded" || e.Kind == "failed" {
		return a.d.EmitDurable(ev)
	}
	a.d.Emit(ev)
	return nil
}

// sandboxSources hands sandboxes the clone source a build would use.
type sandboxSources struct{ b *builds.Service }

func (s sandboxSources) CloneSource(ctx context.Context, project, service string) (runs.CloneSource, error) {
	src, err := s.b.CloneSource(ctx, project, service)
	return runs.CloneSource{URL: src.URL, DefaultBranch: src.DefaultBranch, Token: src.Token, User: src.User}, err
}

// buildsSettingsAdapter satisfies builds.SettingsProvider against the
// db.DB. Same layering rationale as notifyAdapter — the builds/
// package shouldn't import db/.
type buildsSettingsAdapter struct{ db *db.DB }

func (a buildsSettingsAdapter) GetBuildSettings(ctx context.Context) (builds.BuildSettingsView, error) {
	v, err := a.db.GetBuildSettings(ctx)
	if err != nil {
		return builds.BuildSettingsView{}, err
	}
	return builds.BuildSettingsView{
		MaxConcurrent:      v.MaxConcurrent,
		MaxConcurrentSet:   v.MaxConcurrentSet,
		MemoryLimit:        v.MemoryLimit,
		MemoryRequest:      v.MemoryRequest,
		CPULimit:           v.CPULimit,
		CPURequest:         v.CPURequest,
		RegistryAuthSecret: v.RegistryAuthSecret,
		RegistryHost:       v.RegistryHost,
	}, nil
}

// ghInstallResolverFunc adapts a plain func to the
// builds.InstallationResolver interface — saves declaring a struct
// type just to wire one closure. Kept package-private; the only
// caller is the wiring above.
type ghInstallResolverFunc func(ctx context.Context, owner, repo string) (int64, error)

func (f ghInstallResolverFunc) ResolveInstallationForRepo(ctx context.Context, owner, repo string) (int64, error) {
	return f(ctx, owner, repo)
}

// errorScanSkipNotifier turns an error-scanner skip-ahead into a
// notification, at most once an hour: skipped lines are never scanned,
// so the Errors tab and error alerts under-report until log volume
// drops.
func errorScanSkipNotifier(d *notify.Dispatcher) func(context.Context, int64) {
	var (
		mu   sync.Mutex
		last time.Time
		acc  int64
	)
	return func(_ context.Context, skipped int64) {
		mu.Lock()
		acc += skipped
		if !last.IsZero() && time.Since(last) < time.Hour {
			mu.Unlock()
			return
		}
		total := acc
		acc, last = 0, time.Now()
		mu.Unlock()
		msg := fmt.Sprintf("Log volume outran the error scanner, so %d log lines were skipped without being checked for errors. "+
			"The Errors tab and error alerts under-report while this lasts. Watch kuso_errorscan_lag_rows.", total)
		d.Emit(notify.Event{
			Type:        notify.EventAlertFired,
			Title:       "⚠ Error scanner fell behind",
			Description: msg,
			Body:        msg,
			Severity:    "warn",
			Fields:      []notify.EventField{{Name: "Skipped lines", Value: strconv.FormatInt(total, 10) + " lines skipped", Inline: true}},
		})
	}
}

// productionReleaseRunner is the release runner of the paths that deploy
// to production: it holds services that ask for a rehearsal until one
// passed.
func productionReleaseRunner(kc *kube.Client, rehearsals *rehearsal.Service) *releaserun.Runner {
	r := releaserun.New(kc)
	if rehearsals != nil {
		r.Rehearsals = rehearsals
	}
	return r
}
