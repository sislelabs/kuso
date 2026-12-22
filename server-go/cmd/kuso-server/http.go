package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	httpsrv "kuso/server/internal/http"
)

// startHTTPServer listens before anything else is up; handler answers from
// boot until the router replaces it.
func startHTTPServer(sigCtx context.Context, stop context.CancelFunc, addr string, handler http.Handler, logger *slog.Logger) *http.Server {
	srv := &http.Server{
		Addr:    addr,
		Handler: handler,
		// ReadHeaderTimeout caps the slowloris-style header-trickle
		// vector; ReadTimeout caps the body. WriteTimeout stays 0 so
		// the SSE log streamer + WS log tail aren't capped — each
		// has its own per-request timeout via context.WithTimeout in
		// the handler. IdleTimeout closes idle keep-alive sockets so
		// they don't pin memory forever.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB; chimw.RequestID + auth fit in well under
		// BaseContext gives every request a context that derives from
		// the server's lifecycle. On graceful Shutdown, the handler
		// goroutines still in flight see ctx.Done() and unwind — in
		// particular the long-lived log-tail WS goroutines, which
		// would otherwise hang the rolling update past srv.Shutdown's
		// timeout. sigCtx is the right parent: it cancels on
		// SIGTERM/SIGINT, which is exactly when we want WSes to
		// close.
		BaseContext: func(_ net.Listener) context.Context { return sigCtx },
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Error("http server: listen", "addr", addr, "err", err)
		os.Exit(1)
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "err", err)
			stop()
		}
	}()
	return srv
}

// routerDeps hands the wired services to the API routes.
func (cp *controlPlane) routerDeps(ctx context.Context) httpsrv.Deps {
	logger := cp.logger
	vulnGateInvalidate := func() {
		if cp.vulnGate != nil {
			cp.vulnGate.InvalidateSettings()
		}
	}
	return httpsrv.Deps{
		DB:                    cp.database,
		RegistryAuth:          cp.registryAuth,
		Incidents:             cp.incidentMgr,
		IncidentCfgInvalidate: cp.incidentCfgProvider.Invalidate,
		VulnGateInvalidate:    vulnGateInvalidate,
		LogDB:                 cp.logDB,
		Issuer:                cp.issuer,
		Projects:              cp.projSvc,
		Secrets:               cp.secSvc,
		Builds:                cp.buildSvc,
		Logs:                  cp.logsSvc,
		Config:                cp.cfgSvc,
		Status:                cp.statSvc,
		Addons:                cp.addonSvc,
		Upgrade:               cp.upgradeSvc,
		Rehearsals:            cp.rehearsalSvc,
		Crons:                 cp.cronSvc,
		Runs:                  cp.runSvc,
		ProjectSecrets:        cp.projectSecretSvc,
		InstanceSecrets:       cp.instanceSecretSvc,
		InstancePG:            cp.instancePGSvc,
		Audit:                 cp.auditSvc,
		Github:                cp.ghDeps,
		Previews:              cp.previewDisp,
		Notify:                cp.notifyDisp,
		Spec:                  cp.specRecon,
		Trash:                 cp.binSvc,
		Kube:                  cp.kubeClient,
		Namespace:             cp.namespace,
		UsageHistory:          cp.usageStore,
		Updater:               cp.updaterSvc,
		Logger:                logger,
		BaseCtx:               ctx,
	}
}
