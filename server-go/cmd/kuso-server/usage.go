package main

import (
	"context"
	"time"

	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/podusage"
)

// startUsageSampling keeps the Metrics panel history.
func (cp *controlPlane) startUsageSampling(ctx context.Context) {
	logger := cp.logger
	// Per-service CPU/memory history for the Metrics panel. Sampled on
	// every replica rather than under the leader lease: whichever replica
	// serves the request reads its own store. Five-minute buckets go to
	// Postgres and are loaded back here, so a restart keeps the history.
	if cp.kubeClient != nil {
		cp.usageStore = podusage.NewStore()
		if cp.database != nil {
			persister := &podusage.Persister{DB: cp.database, Store: cp.usageStore, Logger: logger.With("component", "podusage")}
			loadCtx, cancelLoad := context.WithTimeout(ctx, 15*time.Second)
			if err := persister.Load(loadCtx, time.Now()); err != nil {
				logger.Warn("podusage: loading saved history failed; starting empty", "err", err)
			}
			cancelLoad()
			cp.goSafe(logger, "podusage-persist", func() { persister.Run(ctx) })
		}
		usageSampler := &podusage.Sampler{Kube: cp.kubeClient, Store: cp.usageStore, Logger: logger.With("component", "podusage")}
		cp.goSafe(logger, "podusage", func() { usageSampler.Run(ctx) })
	}
	if cp.kubeClient != nil {
		httphandlers.WarmInsights()
	}
}
