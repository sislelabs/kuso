package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"kuso/server/internal/activator"
	"kuso/server/internal/kube"
)

func newActivatorServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// No WriteTimeout: it would cut WebSocket/SSE streams. Idle
		// keep-alive connections from traefik are what this bounds.
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: activator.MaxHeaderBytes,
	}
}

// runActivator runs the scale-to-zero activator proxy (the --activator
// mode). It builds only a kube client + an HTTP server — no DB, no
// router, no leader election. Several activator replicas can run; they
// converge because all shared state (desired replicas) lives on the
// Deployment object.
func runActivator(addr string, logger *slog.Logger) {
	kc, err := kube.NewClient()
	if err != nil {
		logger.Error("activator: kube client", "err", err)
		os.Exit(2)
	}
	act := activator.New(kc, logger.With("component", "activator"))
	srv := newActivatorServer(addr, act.Handler())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	act.WatchEnvs(ctx)
	go act.KeepActive(ctx)
	if peerAddr := envOr("KUSO_ACTIVATOR_PEER_ADDR", ":3001"); peerAddr != "off" {
		go func() {
			if err := act.ServeStalePeers(ctx, peerAddr, envOr("KUSO_NAMESPACE", "kuso")); err != nil {
				logger.Warn("activator: stale peer listener stopped; serve-stale copies stay per replica", "err", err)
			}
		}()
	}
	logger.Info("kuso activator listening", "addr", addr)
	if err := act.Serve(ctx, srv, activator.ResolveDrainConfig(), logger); err != nil && err != http.ErrServerClosed {
		logger.Error("activator: serve", "err", err)
		os.Exit(1)
	}
}
