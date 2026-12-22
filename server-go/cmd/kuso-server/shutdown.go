package main

import (
	"context"
	"net/http"
	"time"

	httphandlers "kuso/server/internal/http/handlers"
)

// shutdown drains HTTP, then the workers.
func (cp *controlPlane) shutdown(srv *http.Server, cancelWorkers context.CancelFunc) {
	logger := cp.logger
	// Step 1: stop accepting new HTTP requests. The deadline gives
	// in-flight WS log-tails room to close their conn frame after
	// their BaseContext (sigCtx) cancels — 10s wasn't enough and
	// rolling updates left orphan WS readers on the outgoing pod.
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("graceful shutdown failed", "err", err)
	}
	// Hijacked connections are not srv.Shutdown's. Commands get what is left
	// of its deadline.
	httphandlers.DrainExec(shutdownCtx)
	// Step 2: give workers `workerDrain` to finish their current
	// tick. They share workerCtx; we cancel it after the timer.
	logger.Info("draining background workers", "timeout", workerDrain)
	drainCtx, cancelDrain := context.WithTimeout(context.Background(), workerDrain)
	defer cancelDrain()
	if p := cp.activeBuildPoller.Load(); p != nil && !p.WaitForPromotions(drainCtx) {
		logger.Warn("build promotions still in flight at shutdown; the next leader's poller retries them")
	}
	<-drainCtx.Done()
	cancelWorkers()
	settled := time.After(shutdownSettle)
	cp.notifyDisp.WaitSends(shutdownSettle)
	// Brief settle to let any goroutine that read ctx.Done() finish
	// its return path. Doesn't need to be exact — Postgres
	// connections close fast.
	<-settled
	logger.Info("shutdown complete")
}

// Shutdown budget. preStop (deploy/server-go.yaml) + these must stay
// inside terminationGracePeriodSeconds, or SIGKILL lands before
// cancelWorkers releases the leader leases (ReleaseOnCancel) and the
// next pod waits a whole LeaseDuration with no singletons running.
// TestShutdownFitsTerminationGrace enforces it.
const (
	httpShutdownTimeout = 20 * time.Second
	workerDrain         = 15 * time.Second
	shutdownSettle      = 2500 * time.Millisecond // DrainExec's last 2 s included
)
