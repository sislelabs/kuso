package crons

import (
	"context"
	"log/slog"

	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
)

// HealSchedules rewrites the addon backup and cron schedules older versions
// stored in a form Kubernetes refuses though it means something: Sunday as 7,
// stray spaces, `@Daily`. Volume backups are normalized when their CronJob is
// built. One that can't be read is logged here and shown in backup health.
func (s *Service) HealSchedules(ctx context.Context, log *slog.Logger) {
	projs, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		log.Warn("schedule heal: list projects", "err", err)
		return
	}
	for i := range projs {
		project := projs[i].Name
		ns := s.nsFor(ctx, project)
		addons, err := s.Kube.ListProjectAddons(ctx, ns, project)
		if err != nil {
			log.Warn("schedule heal: list addons", "project", project, "err", err)
		}
		for j := range addons {
			a := &addons[j]
			if a.Spec.Backup == nil || !scheduleNeedsHeal(log, "addon", a.Name, a.Spec.Backup.Schedule) {
				continue
			}
			_, err := s.Kube.UpdateKusoAddonWithRetry(ctx, ns, a.Name, func(cr *kube.KusoAddon) error {
				if cr.Spec.Backup != nil {
					cr.Spec.Backup.Schedule = healedSchedule(cr.Spec.Backup.Schedule)
				}
				return nil
			})
			logHealed(log, "addon", a.Name, a.Spec.Backup.Schedule, err)
		}
		list, err := s.Kube.ListProjectCrons(ctx, ns, project)
		if err != nil {
			log.Warn("schedule heal: list crons", "project", project, "err", err)
		}
		for j := range list {
			c := &list[j]
			if !scheduleNeedsHeal(log, "cron", c.Name, c.Spec.Schedule) {
				continue
			}
			_, err := s.Kube.UpdateKusoCronWithRetry(ctx, ns, c.Name, func(cr *kube.KusoCron) error {
				cr.Spec.Schedule = healedSchedule(cr.Spec.Schedule)
				return nil
			})
			logHealed(log, "cron", c.Name, c.Spec.Schedule, err)
		}
	}
}

func scheduleNeedsHeal(log *slog.Logger, kind, name, schedule string) bool {
	if schedule == "" {
		return false
	}
	out, err := cronsched.Normalize(schedule)
	if err != nil {
		log.Warn("Kubernetes refuses this schedule, so it never runs; set a valid one", "kind", kind, "name", name, "err", err)
		return false
	}
	return out != schedule
}

func healedSchedule(schedule string) string {
	if out, err := cronsched.Normalize(schedule); err == nil {
		return out
	}
	return schedule
}

func logHealed(log *slog.Logger, kind, name, was string, err error) {
	if err != nil {
		log.Warn("schedule heal: update", "kind", kind, "name", name, "err", err)
		return
	}
	log.Info("rewrote a schedule Kubernetes refuses", "kind", kind, "name", name, "was", was, "now", healedSchedule(was))
}
