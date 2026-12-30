package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"kuso/server/internal/kube"
)

// MigrateLegacySubscribedAddons seeds spec.SubscribedAddons on every
// service that has no list from what it mounts (unlistedSubscription), so
// no pod changes. AddService writes a list itself, so only services
// made before it did have none: once they are done the pass reads the cached
// services and writes nothing.
//
// Called on leader startup, after MigrateLegacySharedEnvKeys (so both
// fields are settled before the env-CR pod rolls).
func (s *Service) MigrateLegacySubscribedAddons(ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	projects, err := s.List(ctx)
	if err != nil {
		logger.WarnContext(ctx, "subscribed-addons migration: list projects failed",
			"err", err)
		return
	}
	migrated, skipped, failed := 0, 0, 0
	for _, p := range projects {
		ns, err := s.namespaceFor(ctx, p.Name)
		if err != nil {
			logger.WarnContext(ctx, "subscribed-addons migration: namespace lookup failed",
				"project", p.Name, "err", err)
			continue
		}
		svcs, err := s.ListServices(ctx, p.Name)
		if err != nil {
			logger.WarnContext(ctx, "subscribed-addons migration: list services failed",
				"project", p.Name, "err", err)
			continue
		}
		for i := range svcs {
			svc := &svcs[i]
			if svc.Spec.SubscribedAddons != nil {
				skipped++
				continue
			}
			short := shortServiceName(p.Name, svc.Name)
			shortAddons, err := s.unlistedSubscription(ctx, p.Name, short)
			if err == nil {
				_, err = s.migrateOneServiceAddons(ctx, ns, p.Name, short, shortAddons)
			}
			if err != nil {
				failed++
				logger.WarnContext(ctx, "subscribed-addons migration: service failed",
					"project", p.Name, "service", svc.Name, "err", err)
				continue
			}
			migrated++
			logger.InfoContext(ctx, "subscribed-addons migration: service migrated",
				"project", p.Name, "service", svc.Name, "addons", len(shortAddons))
		}
	}
	logger.InfoContext(ctx, "subscribed-addons migration complete",
		"migrated", migrated, "skipped", skipped, "failed", failed)
}

// migrateOneServiceAddons writes the list on one service and mirrors it on
// its envs: one write each. Holds the per-service lock.
func (s *Service) migrateOneServiceAddons(ctx context.Context, ns, project, shortService string, addons []string) (*kube.KusoService, error) {
	mu := s.lockService(project, shortService)
	defer mu.Unlock()
	updated, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, serviceCRName(project, shortService), func(svc *kube.KusoService) error {
		// Checked on the live object: a save or another replica's pass may
		// have set the list since the cached read.
		if svc.Spec.SubscribedAddons != nil {
			return kube.ErrAbortRetry
		}
		svc.Spec.SubscribedAddons = append([]string{}, addons...)
		return nil
	})
	if err != nil {
		if errors.Is(err, kube.ErrAbortRetry) {
			return nil, nil
		}
		return nil, fmt.Errorf("update service: %w", err)
	}
	// No marker in the write above, so a pass that works has none to clear;
	// one that fails leaves it for the repair loop.
	return updated, s.propagate(ctx, ns, project, shortService, updated, changedFields{EnvVars: true}, readPropagation(updated))
}
