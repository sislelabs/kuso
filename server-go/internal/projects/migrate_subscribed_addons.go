package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"kuso/server/internal/kube"
)

// MigrateLegacySubscribedAddons seeds spec.SubscribedAddons on every
// existing service from what it mounts (unlistedSubscription), so the
// upgrade is zero-churn. Idempotent + bounded: services already migrated are
// skipped.
//
// Called once on leader startup, after MigrateLegacySharedEnvKeys (so
// both fields are settled before the env-CR pod rolls).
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

// migrateOneServiceAddons patches a single service's SubscribedAddons
// to the supplied list + runs propagation. Holds the per-service lock.
func (s *Service) migrateOneServiceAddons(ctx context.Context, ns, project, shortService string, addons []string) (*kube.KusoService, error) {
	mu := s.lockService(project, shortService)
	defer mu.Unlock()
	fresh, err := s.GetService(ctx, project, shortService)
	if err != nil {
		return nil, fmt.Errorf("re-fetch service: %w", err)
	}
	if fresh.Spec.SubscribedAddons != nil {
		return fresh, nil
	}
	// RMW under optimistic concurrency; re-check the already-migrated
	// guard against the fresh object so a racing migrator can't double-set.
	updated, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, serviceCRName(project, shortService), func(svc *kube.KusoService) error {
		if svc.Spec.SubscribedAddons != nil {
			return kube.ErrAbortRetry
		}
		svc.Spec.SubscribedAddons = append([]string{}, addons...)
		markPropagation(svc, changedFields{EnvVars: true})
		return nil
	})
	if err != nil {
		if errors.Is(err, kube.ErrAbortRetry) {
			return fresh, nil
		}
		return nil, fmt.Errorf("update service: %w", err)
	}
	return updated, s.propagateChangedToEnvs(ctx, ns, project, shortService, updated, changedFields{EnvVars: true})
}
