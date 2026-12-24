package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	ghpkg "kuso/server/internal/github"
	httpsrv "kuso/server/internal/http"
	"kuso/server/internal/kube"
	"kuso/server/internal/previewdb"
	"kuso/server/internal/safego"
)

// wirePreviews builds the dispatcher for pushes and pull requests.
func (cp *controlPlane) wirePreviews(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// The preview dispatcher serves GitHub App webhooks and the merge
	// request events deploy hooks receive, so it exists without the App.
	disp := ghpkg.NewDispatcher(kc, cp.buildSvc, cp.namespace, logger)
	disp.NSResolver = cp.nsResolver
	// Wire the spec reconciler so a push to the default
	// branch fetches kuso.yaml via the GitHub Contents API
	// and applies it before builds run (config-as-code).
	// nil when kube is unavailable — the step is skipped.
	disp.Reconciler = cp.specRecon
	disp.Audit = cp.auditSvc
	disp.PreviewRemoved = cp.notifyDisp.PreviewRemoved
	disp.PushHandled = cp.notifyDisp.PushHandled
	// Wire secrets so PR-close cleanup wipes per-env
	// secrets along with the env CR. Without this, every
	// closed PR leaks <project>-<service>-pr-N-secrets.
	disp.Secrets = cp.secSvc
	// Branch envs go through the full env delete on branch delete,
	// so their clones and volumes are reclaimed like a TTL expiry.
	disp.DeleteEnvironment = cp.projSvc.DeleteEnvironment
	// v0.17.0 Phase 2: reviewer-page integration. The
	// reviewer URL is posted as a PR comment and SHARED WITH
	// THE CLIENT, so it must NOT expose the internal platform
	// domain (KUSO_DOMAIN, e.g. kuso.sislelabs.com). Use an
	// explicit neutral review host via KUSO_REVIEW_BASE_URL
	// (e.g. https://review.example.com/r), pointed at the kuso
	// server via DNS + ingress. If it's unset we deliberately
	// leave ReviewBaseURL empty — ensureReviewerSurface then
	// skips posting a reviewer URL rather than leaking the ops
	// domain. (Previously this fell back to KUSO_DOMAIN/r,
	// which handed the client the internal platform hostname.)
	if cp.database != nil {
		disp.DB = cp.database
		disp.ReviewBaseURL = strings.TrimSpace(os.Getenv("KUSO_REVIEW_BASE_URL"))
		if disp.ReviewBaseURL == "" {
			logger.Warn("reviewer URL disabled: set KUSO_REVIEW_BASE_URL to a neutral review host (e.g. https://review.example.com/r) — refusing to leak KUSO_DOMAIN to clients")
		}
	}
	// Pre-populate preview envs with the project's addon
	// connection secrets so the pod boots with DATABASE_URL
	// + REDIS_URL + every other addon-conn env. The shared
	// project secret is appended in dispatcher.ensurePreviewEnv.
	if cp.addonSvc != nil {
		disp.AddonConnSecrets = cp.addonSvc.ConnSecretsForProject
		disp.AutoMountConnSecrets = cp.addonSvc.AutoMountConnSecrets
		// Per-PR postgres clones so reviewers don't share
		// production data. Default ON as of v0.17.4 — the
		// shared-prod fallback (every preview reads/writes
		// the production DB) was too easy to footgun for
		// users who didn't know it existed. Opt out with
		// KUSO_PREVIEW_DB_DISABLED=true for clusters where
		// pg_dump|psql per spawn saturates capacity.
		if os.Getenv("KUSO_PREVIEW_DB_DISABLED") != "true" {
			disp.PreviewDB = previewdb.New(ctx, kc, cp.addonSvc, cp.namespace, logger.With("component", "previewdb"))
		}
		disp.Notifier = notifyAdapter{cp.notifyDisp}
	}
	cp.previewDisp = disp
	safego.Go(logger, "preview-seed-resume", func() { disp.ResumeSeedWatches(ctx) })
}

// wireGithubApp connects the GitHub App, if one is configured.
func (cp *controlPlane) wireGithubApp() {
	kc, logger := cp.kubeClient, cp.logger
	// GitHub App is opt-in; if env vars are missing the webhook +
	// install routes simply aren't registered.
	ghCfg, err := ghpkg.LoadConfig()
	if err != nil {
		logger.Error("github: config", "err", err)
	} else if ghCfg.IsConfigured() {
		ghCli, err := ghpkg.NewClient(ghCfg)
		if err != nil {
			logger.Error("github: client", "err", err)
		} else {
			ghCache := ghpkg.NewDBCache(cp.database)
			cp.previewDisp.WithGithubCache(ghCli, ghCache)
			cp.ghDeps = &httpsrv.GithubDeps{Cfg: ghCfg, Client: ghCli, Cache: ghCache, Dispatcher: cp.previewDisp}
			// Hand the github client to the build service so it can
			// mint a fresh installation token when seeding the
			// clone secret on every build.
			cp.buildSvc.Tokens = ghCli
			// Auto-resolve installations by repo owner. Same cache
			// the UI's `/api/github/installations` endpoint reads,
			// so when a user types a github URL into AddService
			// for a repo their installed App can read, the build
			// finds the installation without manual config.
			cp.buildSvc.InstallResolver = ghInstallResolverFunc(func(ctx context.Context, owner, repo string) (int64, error) {
				return ghpkg.ResolveInstallationForRepo(ctx, ghCache, owner, repo)
			})
			// Preflight before kaniko: catches "App not installed on
			// this owner" / "repo deleted" / "renamed without
			// updating kuso" with one HTTP round-trip instead of a
			// 30-60s failed-clone cycle.
			cp.buildSvc.RepoAccess = ghCli
			cp.ghBridge.set(ghCli)
			// Preview TTL sweep gate: before deleting an expired
			// preview env, ask GitHub whether its PR is still open
			// on any of the project's repos (project defaultRepo +
			// each service's spec.repo — multi-repo projects preview
			// per-service repos). Open → the sweep extends the TTL
			// instead of tearing down an active PR's preview.
			cp.projSvc.PreviewPROpen = func(ctx context.Context, project string, prNumber int) (bool, error) {
				ns := cp.namespace
				if cp.nsResolver != nil {
					ns = cp.nsResolver.NamespaceFor(ctx, project)
				}
				var urls []string
				// A failed project read must surface, not degrade to
				// "no repos": for a single-repo project (services carry
				// no spec.repo) a transient apiserver error here would
				// yield zero URLs → PROpenInAny answers (false, nil) →
				// the sweep tears down a possibly-open PR's preview.
				proj, err := kc.GetKusoProject(ctx, cp.namespace, project)
				if err != nil {
					return false, fmt.Errorf("get project %s: %w", project, err)
				}
				if proj != nil && proj.Spec.DefaultRepo != nil {
					urls = append(urls, proj.Spec.DefaultRepo.URL)
				}
				svcs, err := kc.ListKusoServices(ctx, ns)
				if err != nil {
					return false, fmt.Errorf("list services: %w", err)
				}
				for i := range svcs {
					s := &svcs[i]
					if s.Spec.Project != project && s.Labels[kube.LabelProject] != project {
						continue
					}
					if s.Spec.Repo != nil && s.Spec.Repo.URL != "" {
						urls = append(urls, s.Spec.Repo.URL)
					}
				}
				return ghCli.PROpenInAny(ctx, ghCache, urls, prNumber)
			}
		}
	}
}
