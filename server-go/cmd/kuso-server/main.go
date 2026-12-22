// Command kuso-server is the kuso control-plane HTTP API.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

func main() {
	opts := parseOptions()

	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
		Level: parseLogLevel(os.Getenv("KUSO_LOG_LEVEL")),
	}))
	slog.SetDefault(logger)

	if opts.activator {
		runActivator(opts.addr, logger)
		return
	}

	cp := &controlPlane{namespace: opts.namespace, logger: logger, goSafe: goSafe, newKubeClient: kube.NewClient}
	jwtSecret, previousJWTSecrets := cp.newIssuer()

	// sigCtx cancels on SIGTERM / SIGINT; see workerCtx below for the
	// two-tier shutdown.
	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The listener comes up before the database: until the router is
	// wired, boot answers the probes (live while it makes progress, never
	// ready) and tells API callers it is waiting for its database. Waiting
	// has no deadline; restarting the pod wouldn't bring Postgres back.
	boot := newBootHandler(time.Now)
	handler := &swapHandler{}
	handler.set(boot)
	srv := startHTTPServer(sigCtx, stop, opts.addr, handler, logger)

	database, err := db.OpenWaiting(sigCtx, opts.dbDSN, boot.attempt)
	if err != nil {
		if sigCtx.Err() != nil {
			logger.Info("shutdown signal received while waiting for the database")
			return
		}
		logger.Error("db: open", "err", err, "dsn", redactDSN(opts.dbDSN))
		os.Exit(2)
	}
	defer func() {
		if err := database.Close(); err != nil {
			logger.Error("db: close", "err", err)
		}
	}()
	cp.useDatabase(database)
	cp.wireIssuer()

	// Two-tier shutdown contexts (R4 audit fix):
	//
	//   sigCtx     — signal-driven; cancels on SIGTERM / SIGINT
	//   workerCtx  — long-lived background workers (build poller,
	//                notify dispatcher, samplers, sweeps). Survives
	//                the signal long enough to finish an in-flight
	//                tick instead of being killed mid-write.
	//
	// On signal: cancel HTTP server (stop accepting new requests)
	// → wait `workerDrain` for workers to finish a tick
	// → cancel workerCtx (forces remaining work to abort).
	//
	// Without this split, a build poller that just patched a CR but
	// hadn't finished writing the LogLine batch had its ctx cancelled
	// mid-Postgres-Exec, leaving the kube state ahead of the audit
	// log. Postgres rolls back the partial write, the operator sees
	// the patched CR but kuso has no record — confusing during
	// post-incident review.
	workerCtx, cancelWorkers := context.WithCancel(context.Background())
	defer cancelWorkers()
	// ctx is the alias most code below uses for "the long-running
	// context" — point it at workerCtx so existing callers extend
	// their lifetime through drain. The HTTP server is shut down
	// via srv.Shutdown directly off the sigCtx.Done channel below.
	ctx := workerCtx

	cp.start(ctx, sigCtx, handler, opts.addr, jwtSecret, previousJWTSecrets)

	<-sigCtx.Done()
	logger.Info("shutdown signal received")

	cp.shutdown(srv, cancelWorkers)
}
