// Package http assembles the chi router and middleware chain. Handlers
// live in handlers/. The split keeps router wiring out of individual
// handler files so adding a route is one edit, not two.
package http

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/deps"
	"kuso/server/internal/drains"
	"kuso/server/internal/envisolation"
	"kuso/server/internal/github"
	"kuso/server/internal/gitremote"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/httperr"
	"kuso/server/internal/incidents"
	"kuso/server/internal/installscripts"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/logs"
	"kuso/server/internal/migration"
	"kuso/server/internal/nodejoin"
	"kuso/server/internal/notify"
	"kuso/server/internal/pgupgrade"
	"kuso/server/internal/podusage"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/reconcilehealth"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/registrycreds"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/remediate"
	"kuso/server/internal/runs"
	"kuso/server/internal/secretflow"
	"kuso/server/internal/secrets"
	"kuso/server/internal/serverstate"
	"kuso/server/internal/spa"
	"kuso/server/internal/spec"
	"kuso/server/internal/status"
	"kuso/server/internal/trash"
	"kuso/server/internal/updater"
	"kuso/server/internal/uptime"
	"kuso/server/internal/version"
	"kuso/server/internal/vulnscan"
	"kuso/server/internal/web"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
)

// Deps is the explicit dependency bundle the router needs. Wired in main.
type Deps struct {
	DB *db.DB
	// LogDB is now an alias view of *DB (the SQLite-era split is
	// gone). Held as a separate field so the existing
	// log-search/alerts wiring keeps its types.
	LogDB           *db.LogDB
	Issuer          *auth.Issuer
	Projects        *projects.Service
	Secrets         *secrets.Service
	Builds          *builds.Service
	Logs            *logs.Service
	Config          *config.Service
	Status          *status.Service
	Addons          *addons.Service
	Upgrade         *pgupgrade.Service
	Rehearsals      *rehearsal.Service
	Crons           *crons.Service
	Runs            *runs.Service
	ProjectSecrets  *projectsecrets.Service
	InstanceSecrets *instancesecrets.Service
	InstancePG      *instancepg.Service
	Audit           *audit.Service
	Github          *GithubDeps
	// Previews runs pull/merge request previews; deploy hooks feed it
	// GitLab, Gitea and Forgejo events. nil without kube.
	Previews *github.Dispatcher
	Notify   *notify.Dispatcher
	// Incidents drives the autonomous incident-response agent. Optional —
	// nil → the incident endpoints aren't mounted (kill switch off). The
	// operator endpoints are admin-gated; the agent endpoints (findings/pr)
	// auth via per-incident bearer token on the public router.
	Incidents *incidents.Manager
	// IncidentCfgInvalidate drops the incident Manager's config cache after a
	// settings PUT so the toggle hot-reloads. Optional.
	IncidentCfgInvalidate func()
	// VulnGateInvalidate drops the vulnerability gate's cached settings
	// after an admin PUT. Optional.
	VulnGateInvalidate func()
	// Spec drives POST /api/projects/{p}/apply (config-as-code).
	// Optional: nil → endpoint returns 503.
	Spec *spec.Reconciler
	// Kube + Namespace also surface to the apply handler so it can
	// run the diff. Already implicit in the projects.Service so
	// duplicating them here is a small price for a clean wire.
	Kube *kube.Client
	// RegistryAuth is the kuso-registry credential store; nil when kube
	// is unavailable.
	RegistryAuth *registryauth.Store
	Namespace    string
	// UsageHistory backs the per-service CPU/memory history endpoint.
	// Optional: nil → the route isn't mounted.
	UsageHistory *podusage.Store
	// Updater drives /api/system/version + /update. Optional — when
	// nil the version endpoint reports the running version with update
	// checks off, and the update routes answer 503.
	Updater *updater.Service
	// Trash is the recycle bin deletes go to. Optional: nil gets one that
	// is off (deletes act at once) but still lists, restores and purges.
	Trash  *trash.Service
	Logger *slog.Logger
	// BaseCtx is the server's lifecycle context. Background work
	// kicked off from request handlers (webhook dispatch, preview-DB
	// seeds) derives from this so graceful shutdown cancels them.
	BaseCtx context.Context

	changeRequests *httphandlers.ChangeRequests
}

// GithubDeps bundles the optional GitHub-app surface. Nil when the App
// isn't configured.
type GithubDeps struct {
	Cfg        *github.Config
	Client     *github.Client
	Cache      github.CacheStore
	Dispatcher *github.Dispatcher
}

// shellAllowed is the kill switch every handler that runs a process in a
// pod is given: allowed unless KUSO_SHELL_DISABLED or kuso.shell.disabled.
func (d Deps) shellAllowed() bool { return d.Config == nil || !d.Config.Features().ShellDisabled }

// NewRouter returns the chi router with all routes registered.
func NewRouter(d Deps) http.Handler {
	secretflow.Install(d.Kube)
	r := chi.NewRouter()
	r.Use(chimw.RequestID)
	r.Use(requestIDHeader)
	r.Use(chimw.Recoverer)
	r.Use(shortServiceNames)
	r.Use(slogRequest(d.Logger))
	r.Use(finishWrites)
	// Cap request bodies at 1 MiB. Every JSON handler in this app
	// is small (project / service / addon specs are kilobytes); the
	// log-shipper / WS endpoints don't go through this router. A
	// 1 MiB ceiling stops a malicious client from streaming gigabytes
	// into json.NewDecoder(r.Body).Decode, which would otherwise
	// happily consume the whole stream into memory. The project-import
	// route is the one exception: it ingests whole export tarballs and
	// documents a 16 MiB cap, which the global 1 MiB ceiling would
	// silently break (MaxBytesReader wrapping is outermost-wins).
	r.Use(maxBodyBytes(1 << 20))
	// gzip discrete responses. Mounted AFTER maxBodyBytes (which only
	// touches the request body) and BEFORE the handlers, so it wraps the
	// ResponseWriter every route writes through. Streaming paths opt
	// themselves out — see compressJSON.
	r.Use(compressJSON())
	r.Use(apiSecurityHeadersMW)
	r.Use(metricsMW)
	// Stamp X-Kuso-Server-Version on every response. The web client
	// caches the first value it sees and soft-reloads on next route
	// change when it changes — so a `make ship` followed by an
	// auto-roll picks up new chunks without the user reaching for
	// hard-refresh. Single header read, no allocation per request.
	r.Use(versionHeaderMW(version.Version()))
	// In-flight caps. Without them a slow Postgres or kube list under
	// burst load can pin every goroutine on the 25-conn DB pool and the
	// next legitimate request hangs; past them we 503-fast so callers
	// retry or the LB sees the failure.
	var caller func(*http.Request) (string, bool)
	if d.Issuer != nil {
		caller = d.Issuer.Identify
	}
	r.Use(newInFlightLimiter(caller).middleware)
	r.Use(refuseBadText)
	// Boot-time CRD-stale gate. When the schema preflight at boot
	// surfaces fields this build expects to write but the live CRDs
	// don't carry, refuse /api/* mutating verbs with a 503 + the
	// missing-field list. GET still works so the SPA can load and
	// the operator sees the banner.
	r.Use(refuseWritesIfCRDStale)
	r.Use(dbUnavailableMW)
	if os.Getenv("KUSO_DEV_CORS") == "1" {
		// Loud warning if this leaked into a production env: the
		// header `Access-Control-Allow-Origin: *` lets any origin
		// read the SPA's JSON, defeating same-origin protections.
		// Acceptable for `npm run dev` against a remote API; not
		// for an installed kuso-server. Reuse the kube namespace
		// shape as a heuristic — production runs in `kuso`.
		if d.Logger != nil {
			d.Logger.Warn("KUSO_DEV_CORS=1 — Access-Control-Allow-Origin: * is enabled. " +
				"This MUST NOT be set in a production deploy; remove from env before shipping.")
		}
		r.Use(devCORS)
	}

	// Unauthenticated routes.
	r.Get("/healthz", healthz)
	// /readyz is the LB-facing readiness probe. healthz is liveness
	// (process up); readyz is "ready to serve traffic" (DB reachable,
	// kube cache synced). Splitting them lets the kubelet restart a
	// hung server (livenessProbe → /healthz fail) while the kube-LB
	// drains a pod that's still warming up (readinessProbe → /readyz
	// fail). Without this split, a Postgres outage either takes the
	// pod offline (if /healthz checked DB) or silently 5xxs every
	// request (if it didn't).
	r.Get("/readyz", readyz(d))
	// Prometheus scrape endpoint. Default-gated since v0.9.38 — the
	// raw metrics expose service names, request rates, build counts,
	// leader-election state, etc. Three ways to allow scrape access:
	//
	//   1. KUSO_METRICS_SCRAPE_TOKEN=<secret> — shared bearer; the
	//      bundled in-cluster Prometheus's scrape config sets the
	//      Authorization header to "Bearer <secret>". install.sh
	//      auto-generates this and wires both sides. Recommended.
	//
	//   2. JWT admin bearer — a logged-in admin can hit /metrics
	//      directly. Useful for ad-hoc inspection from a CLI script.
	//
	//   3. KUSO_METRICS_PUBLIC=true — opt out of gating entirely.
	//      Use only when you know the endpoint is otherwise
	//      network-isolated.
	metricsPublic := os.Getenv("KUSO_METRICS_PUBLIC") == "true"
	scrapeToken := os.Getenv("KUSO_METRICS_SCRAPE_TOKEN")
	switch {
	case metricsPublic:
		r.Get("/metrics", promhttp.Handler().ServeHTTP)
	default:
		// Compose by hand: try the scrape-token shortcut first; on
		// miss, fall through to JWT-issuer-middleware → admin-only →
		// promhttp. The shortcut writes 200 and stops; the fall-
		// through writes 401/403 if neither matches.
		jwtChain := d.Issuer.Middleware()(httphandlers.AdminOnly(promhttp.Handler()))
		r.Get("/metrics", func(w http.ResponseWriter, req *http.Request) {
			if scrapeToken != "" && metricsScrapeTokenMatches(req, scrapeToken) {
				promhttp.Handler().ServeHTTP(w, req)
				return
			}
			jwtChain.ServeHTTP(w, req)
		})
	}
	// Per-env metrics export for external scrapers (Grafana Alloy,
	// Prometheus, Grafana Cloud Metrics Endpoint). Same gate as /metrics.
	exportH := &httphandlers.MetricsExportHandler{Kube: d.Kube, Namespace: d.Namespace, Logger: d.Logger}
	exportJWT := d.Issuer.Middleware()(httphandlers.AdminOnly(exportH))
	r.Get("/api/metrics/export", func(w http.ResponseWriter, req *http.Request) {
		if metricsPublic || (scrapeToken != "" && metricsScrapeTokenMatches(req, scrapeToken)) {
			exportH.ServeHTTP(w, req)
			return
		}
		exportJWT.ServeHTTP(w, req)
	})
	// Wire the persistent login rate limiter to the DB. Without this
	// the limiter falls open (no caps) — better than no /login at all
	// on a fresh boot before main has stitched the DB in, but main
	// should call this as early as possible.
	httphandlers.SetRateLimiterDB(d.DB)
	// Behind Traefik the connection peer is always the ingress pod, so
	// with KUSO_TRUSTED_PROXIES unset every client shared one limiter
	// bucket. Default the trusted set to the Traefik ingress pod IPs.
	if d.Kube != nil && d.Kube.Clientset != nil {
		trustCtx := d.BaseCtx
		if trustCtx == nil {
			trustCtx = context.Background()
		}
		httphandlers.StartIngressTrustedProxies(trustCtx, d.Kube.Clientset, d.Logger, time.Minute)
	}

	// /api/status moved behind auth — it exposes server, kube, and
	// operator versions which are useful recon for an attacker
	// fingerprinting the cluster for CVE matches. /healthz stays
	// public with the trimmed {status, version} body, which is what
	// hack/install.sh and the GH release post-deploy probe read.
	authH := &httphandlers.AuthHandler{
		DB:     d.DB,
		Issuer: d.Issuer,
		Config: d.Config,
		Audit:  d.Audit,
		Logger: d.Logger,
	}
	// Rate-limit login at 10 attempts / 30s per (IP, username), plus a
	// looser per-IP cap. Bcrypt makes offline
	// cracking expensive, but online brute-force against a known
	// username has been unrestricted; cap that here.
	r.Post("/api/auth/login", httphandlers.RateLimitedLogin(authH.Login))
	r.With(cookieCSRFMiddleware).Post("/api/auth/logout", authH.Logout)
	r.Get("/api/auth/methods", authH.Methods)

	// Marketplace app icons are static SVG brand marks with no secrets,
	// served publicly so the catalog grid's <img src> tags load without a
	// bearer token (an image tag can't send one). List/get/render stay
	// bearer-protected inside mountAuthenticatedRoutes.
	(&httphandlers.MarketplaceHandler{Logger: d.Logger}).MountPublic(r)

	// Deploy hooks: the token in the path is the credential, so repo
	// webhooks and CI can trigger a build without a JWT.
	if d.Builds != nil {
		hook := &httphandlers.DeployHookHandler{Hooks: d.Builds, Audit: d.Audit, Logger: d.Logger, BaseCtx: d.BaseCtx}
		if d.Projects != nil {
			hook.Images = d.Projects
		}
		if d.Previews != nil {
			hook.Previews = d.Previews
		}
		hook.MountPublic(r)
	}

	// OAuth flows are public (no JWT yet) and end with a redirect
	// carrying the JWT in a cookie. Only mounted when the corresponding
	// env vars are configured.
	if d.Issuer != nil {
		ghOAuth := auth.NewGithubOAuth()
		gOAuth := auth.NewGenericOAuth()
		if ghOAuth != nil || gOAuth != nil {
			oauthH := &httphandlers.OAuthHandler{
				DB: d.DB, Issuer: d.Issuer, Github: ghOAuth, OAuth2: gOAuth, Logger: d.Logger,
			}
			oauthH.MountPublic(r)
		}
	}

	var ghHandler *httphandlers.GithubHandler
	if d.Github != nil && d.Github.Cfg != nil {
		ghHandler = &httphandlers.GithubHandler{
			Cfg:        d.Github.Cfg,
			Client:     d.Github.Client,
			Cache:      d.Github.Cache,
			Dispatcher: d.Github.Dispatcher,
			Logger:     d.Logger,
			DB:         d.DB,
			BaseCtx:    d.BaseCtx,
		}
		if d.Projects != nil {
			ghHandler.Projects = d.Projects
		}
		ghHandler.MountPublic(r)
		// Sweep cold installation limiter entries every hour so the
		// in-memory map doesn't grow forever on multi-tenant SaaS
		// instances that see many GitHub Apps come and go.
		ghHandler.RunInstallLimiterGC(d.BaseCtx)
	}

	// GithubConfigureHandler owns both a PUBLIC route (the App-Manifest
	// callback GitHub redirects the browser to, no bearer) and AUTHED
	// routes (setup-status, configure, manifest). The public + authed
	// mounts happen in different router functions, so they're separate
	// handler instances; the manifest CSRF `state` one issues is signed, so
	// the other can check it.
	if d.Logs != nil {
		(&httphandlers.GithubConfigureHandler{
			Kube:      d.Logs.Kube,
			Namespace: d.Logs.Namespace,
			Audit:     d.Audit,
			Logger:    d.Logger,
			Issuer:    d.Issuer,
		}).MountPublic(r)
	}

	// Invite redemption is public — the invitee has no JWT yet.
	// Token entropy (128 bits / base64url) is the security boundary.
	if d.DB != nil && d.Issuer != nil {
		invitesPub := &httphandlers.InvitesHandler{DB: d.DB, Issuer: d.Issuer, Config: d.Config, Logger: d.Logger}
		invitesPub.MountPublic(r)
	}

	// Node-bootstrap endpoints — pull-mode join. /bootstrap and
	// /bootstrap/register-node are public (the single-use token IS
	// the credential); the admin token-management endpoints below
	// live on the bearer-protected router.
	var bootstrapH *httphandlers.NodeBootstrapHandler
	if d.DB != nil {
		bootstrapH = &httphandlers.NodeBootstrapHandler{DB: d.DB, Audit: d.Audit, Kube: d.Kube, Namespace: d.Namespace, Logger: d.Logger, RegistryAuth: d.RegistryAuth}
		bootstrapH.MountPublic(r)
	}

	// Public reviewer-page endpoints (v0.17.0). The token in the URL
	// IS the credential — no kuso auth required. Mount BEFORE the
	// bearer-gated subrouter below.
	if d.DB != nil {
		reviewH := &httphandlers.PreviewReviewHandler{DB: d.DB, Kube: d.Kube, Namespace: d.Namespace}
		if d.Previews != nil {
			reviewH.Announce = d.Previews.AnnounceReviewDecision
		}
		reviewH.Mount(r)
	}

	// Incident-agent endpoints the in-cluster agent Job calls back into:
	// POST /api/incidents/{id}/findings and /pr. They authenticate with
	// the per-incident bearer token (minted into the Job env), NOT a JWT,
	// so they live on the public router — same rationale as the node-
	// bootstrap callbacks above. The operator-facing endpoints are
	// admin-gated on the authenticated router (mountAuthenticatedRoutes).
	// Gated on d.Incidents (the feature kill switch) AND d.DB — when the
	// incident agent is off, these agent-callback endpoints don't exist at
	// all (no token-probe surface on a server that has no incidents).
	if d.DB != nil && d.Incidents != nil {
		incPub := &httphandlers.IncidentsHandler{
			DB:      d.DB,
			Manager: d.Incidents,
			Audit:   d.Audit,
			Logger:  d.Logger,
		}
		incPub.MountPublic(r)
	}

	// WebSocket log tail. Auth is handled inside the handler (the bearer
	// arrives in the Sec-WebSocket-Protocol header, which middleware
	// can't see), so this route is mounted on the public router.
	if d.Logs != nil && d.Issuer != nil {
		wsH := &httphandlers.LogsWSHandler{
			Svc:    d.Logs,
			Builds: d.Builds,
			Runs:   d.Runs,
			Issuer: d.Issuer,
			DB:     d.DB,
			Logger: d.Logger,
		}
		wsH.Mount(r)
	}

	// Browser terminal WS — interactive pod exec proxied through the
	// kuso server. Mounted on the public router for the same reason
	// the logs WS is (browsers can't carry an Authorization header on
	// a WS upgrade); the handler rolls its own JWT + tenancy gate.
	if d.Projects != nil && d.Kube != nil && d.Issuer != nil {
		termH := &httphandlers.TerminalWSHandler{
			Namespace: d.Namespace,
			Svc:       d.Projects,
			Kube:      d.Kube,
			Issuer:    d.Issuer,
			DB:        d.DB,
			Audit:     d.Audit,
			Logger:    d.Logger,
			// Each handler built from this type needs it, or its exec routes refuse.
			ShellAllowed: d.shellAllowed,
		}
		termH.Mount(r)
	}

	// Addon port-forward WS — admin-gated TCP tunnel from the CLI
	// through the kuso server to an addon pod, so developers can
	// run psql / TablePlus / pg_dump against a cluster-internal
	// database without it being publicly reachable. Same public-
	// router rationale as the terminal WS; the handler does its own
	// JWT + access gate.
	if d.Addons != nil && d.Kube != nil && d.Issuer != nil {
		pfH := &httphandlers.PortForwardWSHandler{
			Svc:    d.Addons,
			Kube:   d.Kube,
			Issuer: d.Issuer,
			DB:     d.DB,
			Audit:  d.Audit,
			Logger: d.Logger,
		}
		if d.Projects != nil {
			pfH.Production = d.Projects.ProductionAddons
		}
		pfH.Mount(r)
	}

	// Authenticated routes — extracted out of NewRouter so this
	// function reads as the high-level chain (middleware → public
	// routes → auth routes → SPA fallback) without sprawling 160
	// lines of handler wiring inline. The auth group itself is
	// still one block with conditional gates per handler — collapsing
	// still one block with conditional gates per handler — collapsing
	// further requires per-handler Module constructors (deferred).
	if d.Trash == nil && d.DB != nil {
		d.Trash = &trash.Service{DB: d.DB, Kube: d.Kube, Namespace: d.Namespace, Projects: d.Projects, Addons: d.Addons, Logger: d.Logger}
	}
	if d.DB != nil {
		d.changeRequests = &httphandlers.ChangeRequests{DB: d.DB, Kube: d.Kube, Namespace: d.Namespace, Audit: d.Audit, Notify: d.Notify, Logger: d.Logger, Replay: r, Projects: d.Projects}
		d.Issuer.SetScopeRefusalHandler(d.changeRequests.ProposeRefused)
	}
	apiSpec := &openAPI{routes: r}
	apiSpec.mounted(func() { mountAuthenticatedRoutes(r, d, authH, ghHandler, bootstrapH, apiSpec) })

	mountMCP(r, d)

	// Public install scripts. Mounted before the SPA fallback so the
	// SPA's NotFound handler doesn't catch them and serve index.html
	// (which is what was happening on /install-cli.sh — users curl|sh'd
	// the homepage HTML and got "syntax error near `<'").
	installscripts.Mount(r.Get)

	// SPA fallback. Anything that isn't an API or webhook route falls
	// through to the embedded web bundle. The embed.FS always contains
	// at least a placeholder index.html so this never panics.
	var spaH http.Handler
	if spaFS, err := web.Dist(); err == nil {
		if h, err := spa.Handler(spaFS, "/api/", "/ws/", "/healthz", "/readyz"); err == nil {
			spaH = h
		} else {
			d.Logger.Warn("spa: handler unavailable", "err", err)
		}
	} else {
		d.Logger.Warn("spa: embedded dist unavailable", "err", err)
	}
	r.NotFound(apiFallback(spaH, http.StatusNotFound))
	r.MethodNotAllowed(apiFallback(spaH, http.StatusMethodNotAllowed))

	return r
}

// mountAuthenticatedRoutes wires every bearer-protected handler in
// one place. Pulled out of NewRouter so the top-level flow
// (middleware → public → auth → SPA) reads cleanly. The handlers
// inside still gate themselves with `if d.X != nil` checks — a
// future Module-interface refactor could formalise that, but the
// current shape works and isn't blocking anything.
func mountAuthenticatedRoutes(
	r chi.Router,
	d Deps,
	authH *httphandlers.AuthHandler,
	ghHandler *httphandlers.GithubHandler,
	bootstrapH *httphandlers.NodeBootstrapHandler,
	apiSpec http.Handler,
) {
	root := r
	r.Group(func(r chi.Router) {
		r.Use(cookieCSRFMiddleware)
		r.Use(httphandlers.RefuseConsoleOriginatedAPI)
		r.Use(d.Issuer.Middleware())
		if d.changeRequests != nil {
			r.Use(d.changeRequests.Propose)
		}
		r.Use(auditWrites(d.Audit))
		r.Use(httphandlers.RefuseNonWriters(d.DB))
		r.Use(httphandlers.RefuseUnsupportedDryRun(oaDryRun))
		gate := &httphandlers.ProductionGate{Kube: d.Kube, Namespace: d.Namespace, Secrets: d.Secrets, Bin: d.Trash}
		if d.Projects != nil {
			gate.Production = d.Projects.ProductionAddons
		}
		r.Use(judgeWrites(d.DB, gate.Production))
		r.Use(gate.Middleware)
		r.Use((&httphandlers.BinGuard{Kube: d.Kube, Namespace: d.Namespace, Bin: d.Trash}).Middleware)
		r.Use(httphandlers.RefuseMissingProject(d.Kube, d.Namespace, d.DB))
		if d.changeRequests != nil {
			d.changeRequests.Mount(r)
		}
		if d.Trash != nil {
			(&httphandlers.TrashHandler{Bin: d.Trash, DB: d.DB, Kube: d.Kube, Namespace: d.Namespace, Audit: d.Audit, Logger: d.Logger}).Mount(r)
		}
		r.Get("/api/auth/session", authH.Session)
		r.Post("/api/auth/session/renew", authH.RenewSession)
		r.Post("/api/ws/ticket", httphandlers.WSTicket(d.Issuer))
		r.With(httphandlers.RequireNotPending(d.DB)).Get("/api/openapi.json", apiSpec.ServeHTTP)

		if d.Status != nil {
			statusH := &httphandlers.StatusHandler{Status: d.Status, Logger: d.Logger}
			r.With(httphandlers.RequireNotPending(d.DB)).Get("/api/status", statusH.Handler())
		}

		if d.Projects != nil {
			projH := &httphandlers.ProjectsHandler{
				Svc:        d.Projects,
				Logger:     d.Logger,
				Kube:       d.Kube,
				Namespace:  d.Namespace,
				Reconciler: d.Spec,
				DB:         d.DB,
				Audit:      d.Audit,
				Usage:      d.UsageHistory,
				Cfg:        d.Config,
				Updater:    d.Updater,
				Dispatch:   root,
				Bin:        d.Trash,
			}
			// Only wire the addon reverter when the addon service exists —
			// assigning a nil *addons.Service to the interface would make
			// a non-nil interface value that panics on call.
			if d.Addons != nil {
				projH.AddonReverter = d.Addons
				projH.Addons = d.Addons
			}
			// Same nil-interface caution as above: only assign when the
			// concrete service exists. Without this the new service's
			// first build never starts and it sits at 0/0 until someone
			// pushes a commit.
			if d.Builds != nil {
				projH.FirstBuildTrigger = d.Builds
			}
			projH.Mount(r)
			projH.MountNeeds(r)
			if d.Kube != nil {
				execH := &httphandlers.TerminalWSHandler{Namespace: d.Namespace, Svc: d.Projects, Kube: d.Kube, DB: d.DB, Audit: d.Audit, Logger: d.Logger, ShellAllowed: d.shellAllowed}
				execH.MountAPI(r)
			}
		}
		// Per-user project preferences (starring + folders for the
		// projects grid). DB-backed; scoped to the JWT user.
		if d.DB != nil {
			prefsH := &httphandlers.UserPrefsHandler{DB: d.DB, Logger: d.Logger}
			prefsH.Mount(r)
		}
		if d.Secrets != nil {
			secH := &httphandlers.SecretsHandler{Svc: d.Secrets, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			if d.Projects != nil {
				secH.RecordWrite = d.Projects.RecordSecretWrite
			}
			secH.Mount(r)
		}
		if d.Builds != nil {
			buildH := &httphandlers.BuildsHandler{Svc: d.Builds, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			buildH.Mount(r)
			(&httphandlers.DeployHookHandler{Hooks: d.Builds, Svc: d.Builds, DB: d.DB, Audit: d.Audit, Logger: d.Logger}).Mount(r)
			checksH := &httphandlers.DeployChecksHandler{DB: d.DB, Builds: d.Builds, Logger: d.Logger}
			if d.Github != nil && d.Github.Client != nil {
				checksH.Compare = d.Github.Client.CompareCommits
			}
			checksH.Mount(r)
		}
		if d.Rehearsals != nil {
			(&httphandlers.RehearsalsHandler{Svc: d.Rehearsals, DB: d.DB, Audit: d.Audit, Logger: d.Logger}).Mount(r)
		}
		// Repo inspection by URL (branches, runtime) — works with no GitHub App.
		(&httphandlers.ReposHandler{Remote: &gitremote.Inspector{}, Logger: d.Logger}).Mount(r.With(httphandlers.RequireNotPending(d.DB)))
		(&httphandlers.LaunchHandler{Remote: &gitremote.Inspector{}, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace, DB: d.DB}).Mount(r.With(httphandlers.RequireNotPending(d.DB)))
		if d.Logs != nil {
			logsH := &httphandlers.LogsHandler{Svc: d.Logs, Builds: d.Builds, Runs: d.Runs, DB: d.DB, Logger: d.Logger}
			logsH.Mount(r)
		}
		if d.DB != nil && d.Issuer != nil {
			adminH := &httphandlers.AdminHandler{DB: d.DB, Issuer: d.Issuer, Audit: d.Audit, Logger: d.Logger}
			adminH.Mount(r)
			settingsH := &httphandlers.SettingsHandler{DB: d.DB, Config: d.Config, Audit: d.Audit, Logger: d.Logger}
			if d.Builds != nil {
				settingsH.OnBuildSettingsChange = d.Builds.InvalidateSettingsCache
			}
			if d.Kube != nil {
				settingsH.Network = &envisolation.Service{Kube: d.Kube, HomeNS: d.Namespace}
			}
			settingsH.Mount(r)

			// Incident-agent settings console: config knobs + secret upload.
			if d.Kube != nil {
				incSettingsH := &httphandlers.IncidentAgentSettingsHandler{
					DB:             d.DB,
					Kube:           d.Kube,
					Namespace:      d.Namespace,
					OnConfigChange: d.IncidentCfgInvalidate,
					Audit:          d.Audit,
					Logger:         d.Logger,
				}
				incSettingsH.Mount(r)
			}
			backupH := httphandlers.NewBackupHandler(d.DB, d.Kube, "", d.Logger)
			backupH.Audit = d.Audit
			backupH.Mount(r)
			usersH := &httphandlers.UsersHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			usersH.Mount(r)
			rolesH := &httphandlers.RolesHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			rolesH.Mount(r)
			groupsH := &httphandlers.GroupsHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			groupsH.Mount(r)
			grantsH := &httphandlers.GrantsHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}
			grantsH.Mount(r)
			invitesH := &httphandlers.InvitesHandler{DB: d.DB, Issuer: d.Issuer, Audit: d.Audit, Logger: d.Logger}
			invitesH.Mount(r)
			if d.Kube != nil {
				(&httphandlers.UptimeHandler{DB: d.DB, Cluster: uptime.KubeCluster{Kube: d.Kube}, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}).Mount(r)
				if d.RegistryAuth != nil {
					(&httphandlers.RegistryAuthHandler{Store: d.RegistryAuth, Audit: d.Audit, Logger: d.Logger}).Mount(r)
				}
				(&httphandlers.EnvIsolationHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger, Svc: &envisolation.Service{
					Kube: d.Kube, HomeNS: d.Namespace, NS: kube.NewProjectNamespaceResolver(d.Kube, d.Namespace),
				}}).Mount(r)
			}
			if d.Kube != nil && d.Projects != nil && d.Addons != nil {
				sweeper := &vulnscan.Sweeper{DB: d.DB, Cluster: vulnscan.KubeCluster{Kube: d.Kube}, Logger: d.Logger}
				(&httphandlers.VulnsHandler{
					DB:       d.DB,
					Services: d.Projects,
					Addons:   d.Addons,
					Live:     vulnscan.Live{Kube: d.Kube, DB: d.DB, Digests: vulnscan.RegistryDigests{}},
					Sweep:    sweeper.Sweep,
					Updater: &vulnscan.AddonUpdater{
						DB:        d.DB,
						Cluster:   vulnscan.KubeCluster{Kube: d.Kube},
						Addons:    vulnscan.KubeAddons{Kube: d.Kube},
						Resolver:  vulnscan.PublicDigests{},
						Notify:    d.Notify,
						Logger:    d.Logger,
						Kube:      d.Kube.Clientset,
						Namespace: d.Namespace,
					},
					OnSettingsChange: d.VulnGateInvalidate,
					Kube:             d.Kube,
					Namespace:        d.Namespace,
					Audit:            d.Audit,
					Logger:           d.Logger,
				}).Mount(r)
			}
			notifH := &httphandlers.NotificationsHandler{DB: d.DB, Logger: d.Logger, Notify: d.Notify, Audit: d.Audit}
			if d.Projects != nil {
				notifH.ProjectExists = func(ctx context.Context, name string) (bool, error) {
					_, err := d.Projects.Get(ctx, name)
					if errors.Is(err, projects.ErrNotFound) {
						return false, nil
					}
					if err != nil {
						return false, err
					}
					return true, nil
				}
			}
			if d.Kube != nil {
				notifH.Live = func(ctx context.Context) (httphandlers.LiveScopes, error) {
					return liveNotificationScopes(ctx, d.Kube)
				}
			}
			notifH.Mount(r)
			drainsH := &httphandlers.DrainsHandler{Store: &drains.SettingStore{DB: d.DB}, Tester: drains.NewSender(), Audit: d.Audit, Logger: d.Logger, ProjectExists: notifH.ProjectExists}
			drainsH.Mount(r)
			tokAdminH := &httphandlers.TokensAdminHandler{DB: d.DB, Issuer: d.Issuer, Audit: d.Audit, Logger: d.Logger}
			tokAdminH.Mount(r)
		}
		if d.Config != nil {
			cfgH := &httphandlers.ConfigHandler{Cfg: d.Config, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
			cfgH.Mount(r)
			// /api/usage: cost rollup derived from NodeMetric +
			// the cost rates the operator set in the Kuso CR.
			// Read-only; defaults safely when rates are unset.
			usageH := &httphandlers.UsageHandler{DB: d.DB, Cfg: d.Config, Logger: d.Logger}
			if d.Projects != nil {
				usageH.ProjectNames = func(ctx context.Context) ([]string, error) {
					ps, err := d.Projects.List(ctx)
					if err != nil {
						return nil, err
					}
					out := make([]string, 0, len(ps))
					for _, p := range ps {
						out = append(out, p.Name)
					}
					return out, nil
				}
			}
			usageH.Mount(r)
		}
		if d.Kube != nil && d.Config != nil {
			depsH := &httphandlers.DepsHandler{
				Kube: d.Kube, Namespace: d.Namespace, DB: d.DB, Logger: d.Logger,
				Settings: func() deps.Settings { return deps.SettingsFrom(d.Config.Settings()) },
			}
			if d.Github != nil && d.Github.Client != nil {
				depsH.PRs = d.Github.Client
				depsH.MissingPermissions = d.Github.Client.MissingDepsPermissions
			}
			if d.Github != nil && d.Github.Cache != nil {
				cache := d.Github.Cache
				depsH.Installation = func(ctx context.Context, owner, repo string) (int64, error) {
					return github.ResolveInstallationForRepo(ctx, cache, owner, repo)
				}
			}
			depsH.Mount(r)
		}
		if d.Kube != nil {
			// Control-plane reconcile-health report + one-click,
			// data-safe remediation. Admin-gated inside the handler.
			// The Scanner is read-only; the Remediator mutates live
			// StatefulSets/CR annotations (audited via d.Audit).
			// Wire the registry probe here too: this instance serves
			// /api/health/reconcile, the one people actually read. The
			// auto-remediate loop in main.go builds its own; a check wired
			// only there never reaches the report.
			rhScanner := &reconcilehealth.Scanner{
				Kube:         d.Kube,
				Images:       builds.NewInClusterImageDeleter(builds.RegistryHost),
				RegistryHost: builds.RegistryHost,
				Platform:     true,
				Settings:     d.DB,
			}
			rhRemediator := &remediate.Remediator{Kube: d.Kube, Audit: d.Audit}
			rhH := &httphandlers.ReconcileHealthHandler{
				Scanner:    rhScanner,
				Reports:    &reconcilehealth.CachedScanner{Scanner: rhScanner, TTL: 30 * time.Second},
				Remediator: rhRemediator,
				DB:         d.DB,
				Namespace:  d.Namespace,
				Logger:     d.Logger,
			}
			rhH.Mount(r)
			(&httphandlers.OrphansHandler{Kube: d.Kube, Namespace: d.Namespace, Audit: d.Audit, Logger: d.Logger}).Mount(r)
		}
		if d.Builds != nil && d.Builds.BuildkitTLS != nil {
			(&httphandlers.BuildkitTLSHandler{Store: d.Builds.BuildkitTLS, Audit: d.Audit, Logger: d.Logger}).Mount(r)
		}
		if d.Addons != nil {
			addonsH := &httphandlers.AddonsHandler{Svc: d.Addons, DB: d.DB, Audit: d.Audit, Logger: d.Logger, Upgrade: d.Upgrade, Bin: d.Trash}
			if d.Projects != nil {
				addonsH.Production = d.Projects.ProductionAddons
			}
			addonsH.Mount(r)
			webuiH := &httphandlers.AddonWebUIHandler{Svc: d.Addons, DB: d.DB, Logger: d.Logger}
			webuiH.Mount(r)
			if d.Projects != nil {
				exportH := &httphandlers.ExportHandler{
					Projects:       d.Projects,
					Addons:         d.Addons,
					ProjectSecrets: d.ProjectSecrets,
					Kube:           d.Kube,
					NSResolver:     d.Addons.NSResolver,
					Namespace:      d.Namespace,
					DB:             d.DB,
					Logger:         d.Logger,
					Audit:          d.Audit,
				}
				exportH.Mount(r)
			}
			if d.Crons != nil {
				cronsH := &httphandlers.CronsHandler{Svc: d.Crons, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
				if d.Github != nil && d.Github.Client != nil {
					cronsH.RepoFiles = httphandlers.GithubRepoFiles{Client: d.Github.Client}
				}
				cronsH.Mount(r)
			}
			if d.Runs != nil {
				runsH := &httphandlers.RunsHandler{Svc: d.Runs, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
				runsH.Mount(r)
				sbH := &httphandlers.SandboxesHandler{Svc: d.Runs, DB: d.DB, Audit: d.Audit, Logger: d.Logger, ShellAllowed: d.shellAllowed}
				sbH.Mount(r)
			}
			if d.ProjectSecrets != nil {
				psH := &httphandlers.ProjectSecretsHandler{Svc: d.ProjectSecrets, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
				psH.Mount(r)
			}
			if d.Kube != nil {
				rcSvc := registrycreds.New(d.Kube, d.Namespace)
				rcSvc.NSResolver = d.Addons.NSResolver
				rcH := &httphandlers.RegistryCredsHandler{Svc: rcSvc, DB: d.DB, Audit: d.Audit, Logger: d.Logger}
				rcH.Mount(r)
			}
			if d.InstanceSecrets != nil {
				isH := &httphandlers.InstanceSecretsHandler{Svc: d.InstanceSecrets, Audit: d.Audit, Logger: d.Logger}
				isH.Mount(r)
			}
			if d.InstancePG != nil {
				ipgH := &httphandlers.InstancePGHandler{Svc: d.InstancePG, Audit: d.Audit}
				ipgH.Mount(r)
			}
			if d.Kube != nil {
				keys := nodejoin.KeyStore{DB: d.DB, Client: d.Kube.Clientset, Namespace: d.Namespace}
				(&httphandlers.SSHKeysHandler{DB: d.DB, Keys: keys, Audit: d.Audit, Logger: d.Logger}).Mount(r)
			}
			logSearchH := &httphandlers.LogSearchHandler{DB: d.DB, LogDB: d.LogDB, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}
			logSearchH.Mount(r)
			(&httphandlers.RequestsHandler{DB: d.DB, LogDB: d.LogDB, Kube: d.Kube, Logger: d.Logger, Namespace: d.Namespace}).Mount(r)
			alertsH := &httphandlers.AlertsHandler{DB: d.DB, Audit: d.Audit, Logger: d.Logger, Notify: d.Notify}
			alertsH.Mount(r)
			errH := &httphandlers.ErrorsHandler{DB: d.DB, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}
			errH.Mount(r)
			if d.UsageHistory != nil {
				(&httphandlers.ServiceUsageHandler{Store: d.UsageHistory, DB: d.DB, Kube: d.Kube, Namespace: d.Namespace}).Mount(r)
			}
		}
		if d.Audit != nil {
			auditH := &httphandlers.AuditHandler{Svc: d.Audit, DB: d.DB, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}
			auditH.Mount(r)
			if d.DB != nil {
				sessH := &httphandlers.SessionsHandler{Audit: d.Audit, DB: d.DB, Logger: d.Logger, API: root, Kube: d.Kube, Namespace: d.Namespace}
				if d.Projects != nil {
					sessH.Vars = d.Projects
				}
				sessH.Mount(r)
			}
		}
		// Incident-response agent — operator-facing endpoints (list,
		// detail, feedback, resolve). Admin-gated at the handler. The
		// agent-facing /findings + /pr endpoints are mounted on the
		// PUBLIC router (incident-token auth, no JWT) in NewRouter.
		if d.Incidents != nil {
			incH := &httphandlers.IncidentsHandler{
				DB:      d.DB,
				Manager: d.Incidents,
				Audit:   d.Audit,
				Logger:  d.Logger,
			}
			incH.Mount(r)
		}
		// Coolify import — read-only preview now, commit endpoint
		// follow-up. Admin-only at the handler level; mounted
		// unconditionally so a fresh install can run the wizard
		// against an upstream Coolify before importing anything.
		(&httphandlers.ImportCoolifyHandler{
			Logger:    d.Logger,
			Migration: &migration.Service{Projects: d.Projects, Addons: d.Addons, Logger: d.Logger},
			Audit:     d.Audit,
		}).Mount(r)
		// Docker Compose import — convert-only preview. Writes nothing;
		// the UI feeds the generated kuso.yaml back through
		// POST /api/projects/{p}/apply to create resources.
		(&httphandlers.ImportComposeHandler{Logger: d.Logger}).Mount(r)
		// App marketplace — read-only catalog + render. The UI/CLI feed
		// the rendered kuso.yaml back through POST /api/projects/{p}/apply.
		(&httphandlers.MarketplaceHandler{Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}).Mount(r)
		if bootstrapH != nil {
			bootstrapH.MountAdmin(r)
		}
		if d.Logs != nil { // Logs implies a kube client; reuse it for /api/kubernetes/*.
			kubeH := &httphandlers.KubernetesHandler{Kube: d.Logs.Kube, Namespace: d.Logs.Namespace, DB: d.DB, Addons: d.Addons, Audit: d.Audit, Logger: d.Logger, RegistryAuth: d.RegistryAuth}
			kubeH.Mount(r)
			r.Get("/api/kubernetes/nodes/{name}/remove-preflight", kubeH.RemoveNodePreflight)
			r.Post("/api/kubernetes/nodes/{name}/uncordon", kubeH.UncordonNode)
			// Addons is the ownership + per-project-namespace resolver for
			// every addon-scoped backup/SQL route; without it the handler
			// falls back to home-namespace-only resolution.
			backupsH := &httphandlers.BackupsHandler{Kube: d.Logs.Kube, DB: d.DB, Audit: d.Audit, Addons: d.Addons, Namespace: d.Logs.Namespace, Logger: d.Logger,
				CheckStorage: httphandlers.HeadBackupBucket}
			if d.Upgrade != nil {
				d.Upgrade.Snapshot = backupsH.SnapshotAddon
			}
			backupsH.Mount(r)
			if d.Projects != nil {
				d.Projects.RetainedBackups = backupsH.RetainedBackups
			}
			// One-shot, per bucket: bind pre-existing backups to the
			// addons that own them now (see backups_owner.go).
			go func() {
				for attempt := 0; attempt < 5; attempt++ {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
					err := backupsH.ClaimLegacyBackupOwners(ctx)
					cancel()
					if err == nil {
						return
					}
					d.Logger.Warn("backup: claim legacy backup owners", "attempt", attempt+1, "err", err)
					time.Sleep(time.Duration(attempt+1) * time.Minute)
				}
			}()
		}
		// Mounted even without an updater: GET /api/system/version still
		// reports the running version, and the write routes answer 503.
		upH := &httphandlers.UpdaterHandler{Svc: d.Updater, Audit: d.Audit, Logger: d.Logger, Kube: d.Kube, Namespace: d.Namespace}
		upH.Mount(r)
		if ghHandler != nil {
			ghHandler.MountAuthed(r)
		} else {
			(&httphandlers.GithubHandler{Logger: d.Logger, DB: d.DB}).MountUnconfigured(r)
		}
		// GitHub App self-service setup. Mounted unconditionally:
		// when the App isn't configured yet, this is the ONLY way a
		// user can configure it from the UI without reinstalling.
		if d.Logs != nil {
			(&httphandlers.GithubConfigureHandler{
				Kube:      d.Logs.Kube,
				Namespace: d.Logs.Namespace,
				Audit:     d.Audit,
				Logger:    d.Logger,
				Issuer:    d.Issuer,
			}).Mount(r)
		}
	})
}

// cookieCSRFMiddleware protects browser cookie-authenticated mutations.
// CLI/API clients use Authorization: Bearer and usually do not send Origin;
// those remain allowed. Browser requests riding the HttpOnly session cookie
// must prove same-origin via Origin or Referer before unsafe methods run.
func cookieCSRFMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isSafeMethod(r.Method) || !hasSessionCookie(r) || hasBearerAuth(r) {
			next.ServeHTTP(w, r)
			return
		}
		if sameOriginHeaderAllowed(r) {
			next.ServeHTTP(w, r)
			return
		}
		httperr.Write(w, http.StatusForbidden, "csrf origin check failed: the Origin or Referer header does not match this server")
	})
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	default:
		return false
	}
}

func hasSessionCookie(r *http.Request) bool {
	tok, _ := auth.SessionCookieToken(r)
	return tok != ""
}

// hasBearerAuth reports whether the request carries a bearer token that
// the auth middleware will ACTUALLY use to authenticate.
//
// This MUST stay byte-for-byte in agreement with auth.bearerToken's
// header branch. It previously used EqualFold plus a bare length check,
// while bearerToken uses a case-SENSITIVE HasPrefix and rejects an
// empty/whitespace token. That divergence was a CSRF bypass: headers
// like "bearer x", "BEARER x" or "Bearer \t" satisfied this function
// (so the CSRF origin check was skipped) but NOT bearerToken (so the
// request authenticated via the victim's session cookie instead).
// Keep the two in lockstep — see TestHasBearerAuthMatchesBearerToken.
func hasBearerAuth(r *http.Request) bool {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) {
		return false
	}
	return strings.TrimSpace(h[len(prefix):]) != ""
}

func sameOriginHeaderAllowed(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		return sameOriginHost(origin, r.Host)
	}
	if referer := r.Header.Get("Referer"); referer != "" {
		return sameOriginHost(referer, r.Host)
	}
	return false
}

func sameOriginHost(raw, host string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	return strings.EqualFold(u.Host, host)
}

// devCORS adds permissive CORS headers. Only mounted when
// maxBodyBytes wraps every request body in http.MaxBytesReader. The
// JSON handlers used to call json.NewDecoder(r.Body).Decode(...) on
// the raw, unbounded body — a malicious client could stream gigabytes
// at us and exhaust memory. MaxBytesReader caps the read; the decoder
// errors out with "http: request body too large" once the limit is
// hit, which our handlers map to 400.
// metricsRequests counts HTTP requests by status class. Cardinality
// stays low (one bucket per HTTP class × method) so the histogram
// doesn't explode at high traffic. promhttp's default handler
// auto-exposes go_*, process_*, and these.
var metricsRequests = promauto.NewCounterVec(prometheus.CounterOpts{
	Namespace: "kuso",
	Subsystem: "http",
	Name:      "requests_total",
	Help:      "HTTP requests handled by kuso-server, partitioned by method and status class.",
}, []string{"method", "status_class"})

var metricsRequestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Namespace: "kuso",
	Subsystem: "http",
	Name:      "request_duration_seconds",
	Help:      "HTTP request latency in seconds.",
	Buckets:   prometheus.DefBuckets,
}, []string{"method"})

// versionHeaderMW stamps X-Kuso-Server-Version on every response. The
// web client uses this for cache-bust-on-roll: it caches the first
// value seen and soft-reloads on next route change when it differs
// from a fresher response. Cheap (one header set, no allocs).
func versionHeaderMW(v string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Kuso-Server-Version", v)
			next.ServeHTTP(w, r)
		})
	}
}

// apiSecurityHeadersMW applies the security headers SPA HTML already
// gets to /api/* responses. Two things matter most:
//
//   - X-Content-Type-Options: nosniff blocks a browser from
//     reinterpreting a JSON response as a script via content sniffing
//     (the basis of some XSSI attacks against JSON callbacks).
//   - Cache-Control: no-store stops a forward proxy or browser cache
//     from holding onto sensitive responses (auth/session, env vars,
//     secrets). The CSRF/Auth handlers individually set these on the
//     most sensitive paths today, but blanket no-store on /api/* makes
//     the policy robust against future handlers that forget.
//
// We only set Cache-Control if the handler hasn't set one already —
// /api/builds/.../logs and similar streaming endpoints set their own
// caching policy and we don't want to clobber it.
func apiSecurityHeadersMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("Referrer-Policy", "no-referrer")
			if h.Get("Cache-Control") == "" {
				h.Set("Cache-Control", "no-store")
			}
		}
		next.ServeHTTP(w, r)
	})
}

// metricsMW records request count + duration. Wrap before maxBody so
// we count the bytes-rejected 413s, after Recoverer so we don't lose
// the metric on panic recovery.
func metricsMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := &statusRecorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(ww, r)
		statusClass := "5xx"
		switch {
		case ww.status < 200:
			statusClass = "1xx"
		case ww.status < 300:
			statusClass = "2xx"
		case ww.status < 400:
			statusClass = "3xx"
		case ww.status < 500:
			statusClass = "4xx"
		}
		metricsRequests.WithLabelValues(r.Method, statusClass).Inc()
		metricsRequestDuration.WithLabelValues(r.Method).Observe(time.Since(start).Seconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.wrote {
		return
	}
	s.status = code
	s.wrote = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if !s.wrote {
		s.wrote = true
	}
	return s.ResponseWriter.Write(b)
}

// Flush proxies to the underlying writer so SSE / streaming handlers
// keep working through the recorder.
func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection: without it a
// handler's SetReadDeadline silently does nothing.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Hijack proxies to the underlying writer so WebSocket upgrades work
// through the recorder. gorilla/websocket's Upgrade does
// `w.(http.Hijacker)`; without this the assertion fails on the
// recorder (which wraps but doesn't pass through the Hijacker
// interface) and Upgrade writes a 500 — every /ws/.../logs request
// dropped 22-byte 500s in the deployments tab.
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := s.ResponseWriter.(http.Hijacker); ok {
		// Mark the response as written so a later WriteHeader (gorilla
		// won't call one but the metric middleware shouldn't second-
		// guess) doesn't double-write.
		s.wrote = true
		s.status = 101
		return h.Hijack()
	}
	return nil, nil, http.ErrNotSupported
}

func maxBodyBytes(n int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				limit := n
				// Project import ingests whole export tarballs; its
				// documented (and handler-enforced) cap is 16 MiB.
				if r.URL.Path == "/api/projects/import" {
					limit = httphandlers.MaxImportRequestBytes
				}
				// Control-plane restore takes a whole pg_dump (admin-only;
				// the handler spools it to disk, never into memory).
				if r.URL.Path == "/api/admin/restore" {
					limit = httphandlers.MaxControlPlaneRestoreBytes
				}
				if r.URL.Path == "/api/admin/restore/state" {
					limit = httphandlers.MaxStateArchiveBytes
				}
				// A sandbox command's stdin is a file `kuso sandbox cp` uploads.
				if isSandboxExecPath(r.URL.Path) {
					limit = httphandlers.MaxSandboxExecRequestBytes
				}
				// GitHub sends payloads of up to 25 MB, for a push with a
				// long commit list. Both check a credential of their own.
				if r.URL.Path == "/api/webhooks/github" || r.URL.Path == "/api/github/webhook" || strings.HasPrefix(r.URL.Path, "/api/hooks/deploy/") {
					limit = httphandlers.MaxWebhookBytes
				}
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// isSandboxExecPath matches /api/projects/{project}/sandboxes/{sandbox}/exec.
func isSandboxExecPath(p string) bool {
	parts := strings.Split(p, "/")
	return len(parts) == 7 && parts[1] == "api" && parts[2] == "projects" && parts[4] == "sandboxes" && parts[6] == "exec"
}

// isStreamingPath reports whether a path serves a long-lived stream
// (WebSocket upgrade or SSE) rather than a discrete response.
//
// Two middlewares need this and must agree: inFlightLimiter (a stream
// would hold a semaphore slot for minutes) and compressJSON (buffering
// a stream in a gzip writer defeats the incremental flush that makes
// live log tailing live — the client would see nothing until the
// compressor's window filled).
func isStreamingPath(path string) bool {
	return strings.HasPrefix(path, "/ws/") ||
		strings.Contains(path, "/logs/stream") ||
		strings.Contains(path, "/events/stream")
}

// compressJSON gzips discrete API responses when the client advertises
// support.
//
// The dashboard polls /api/projects/{p}/describe (project + every
// service + every env, each carrying an embedded CR spec) every few
// seconds. That payload is deeply repetitive JSON — the shape gzip
// handles best — and it was going out uncompressed, making it the
// largest recurring cost on the wire for a remote operator.
//
// Deliberately scoped:
//   - Streaming paths are skipped (see isStreamingPath). chi's Compress
//     wraps the ResponseWriter, and although the wrapper proxies Flush,
//     gzip still withholds bytes until it has enough to emit a block —
//     so a log tail would stall.
//   - Level 5, not the max: past ~5 the CPU cost climbs sharply for a
//     few percent of size on JSON, and the control plane shares a small
//     node with builds.
//   - Content types are enumerated rather than left to chi's default so
//     already-compressed payloads (backup tarballs, gzipped exports)
//     aren't run through the compressor a second time for nothing.
func compressJSON() func(http.Handler) http.Handler {
	compressor := chimw.NewCompressor(5,
		"application/json",
		"text/plain",
		"text/html",
		"text/css",
		"application/javascript",
		// Go's mime table serves .js as text/javascript.
		"text/javascript",
		"image/svg+xml",
	)
	gz := compressor.Handler
	return func(next http.Handler) http.Handler {
		wrapped := gz(next)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isStreamingPath(r.URL.Path) {
				next.ServeHTTP(w, r)
				return
			}
			wrapped.ServeHTTP(w, r)
		})
	}
}

// refuseWritesIfCRDStale returns 503 on /api/* mutating verbs when the
// boot-time schema preflight detected stale CRDs. Read paths (GET,
// HEAD, OPTIONS) still work so the SPA can load and the operator can
// see the banner + log in. The body lists the missing fields so a
// `curl -X POST` returns "go re-apply X, Y, Z" instead of a bare 503.
//
// Pairs with serverstate.SetCRDStale (set once during main boot) and
// readyz (which fails so the LB drains). Without this gate, writes
// would silently succeed at the API level then be pruned by the
// apiserver on the way to the CR — the symptom is "I saved a setting
// and it didn't stick" with no error surfaced anywhere.
func refuseWritesIfCRDStale(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		info := serverstate.CRDStale()
		if info == nil || len(info.Mismatches) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		// Only gate /api/* and only mutating verbs.
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusServiceUnavailable)
		body, _ := json.Marshal(map[string]any{
			"error":      "kuso CRDs are stale — re-apply operator/config/crd/bases/ then restart kuso-server",
			"mismatches": info.Mismatches,
		})
		_, _ = w.Write(body)
	})
}

// KUSO_DEV_CORS=1 — production same-origin must NOT enable this (§6.7
// landmine).
func devCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET,POST,PUT,DELETE,PATCH,OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization,Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// healthz stays unauthenticated and returns the embedded version. The
// shape ({"status":"ok","version":...}) is the same one Phase 0 shipped.
// healthz / readyz live in probes.go.

// requestIDHeader echoes chi's request id (the same one slogRequest logs)
// as X-Request-Id on every response. httperr.Write reads it back from the
// response headers to put it in the error body.
func requestIDHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id := chimw.GetReqID(r.Context()); id != "" {
			w.Header().Set(httperr.RequestIDHeader, id)
		}
		next.ServeHTTP(w, r)
	})
}

// apiFallback answers requests no route matched. Under /api/ (or with no
// SPA available) that is a JSON 404, or 405 when the path exists with
// another method, so API clients never get an HTML shell or plain text.
// Everything else goes to the SPA.
func apiFallback(spaH http.Handler, status int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if spaH != nil && !strings.HasPrefix(r.URL.Path, "/api/") && r.URL.Path != mcpPath {
			spaH.ServeHTTP(w, r)
			return
		}
		msg := fmt.Sprintf("no API route %s %s", r.Method, r.URL.Path)
		if status == http.StatusMethodNotAllowed {
			msg = fmt.Sprintf("method %s not allowed on %s", r.Method, r.URL.Path)
		}
		httperr.Write(w, status, msg)
	}
}

// slogRequest is a thin access-log middleware backed by slog. We don't
// pull in chi/middleware.Logger because its default formatter writes to
// stdout in a format that doesn't compose with our JSON handler.
func slogRequest(logger *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			logger.Info("http",
				"method", r.Method,
				"path", accessLogPath(r),
				"status", ww.Status(),
				"bytes", ww.BytesWritten(),
				"reqid", chimw.GetReqID(r.Context()),
			)
		})
	}
}

// accessLogPath is the request path with any {token} route param masked:
// on the deploy-hook, invite and review routes that segment is the
// credential, and the access log reaches a wider audience than the API.
func accessLogPath(r *http.Request) string {
	path := r.URL.Path
	rctx := chi.RouteContext(r.Context())
	if rctx == nil {
		return path
	}
	for i, k := range rctx.URLParams.Keys {
		if k == "token" && i < len(rctx.URLParams.Values) && rctx.URLParams.Values[i] != "" {
			path = strings.Replace(path, "/"+rctx.URLParams.Values[i], "/{token}", 1)
		}
	}
	return path
}

// metricsScrapeTokenMatches returns true if the request's
// Authorization header carries `Bearer <expected>`. Constant-time
// compare so a timing oracle on the token isn't trivially exploitable.
// Pulled out of the inline closure so the unit test can hit it
// directly.
func metricsScrapeTokenMatches(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	hdr := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(hdr) <= len(prefix) || !strings.EqualFold(hdr[:len(prefix)], prefix) {
		return false
	}
	got := hdr[len(prefix):]
	if len(got) != len(expected) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}
