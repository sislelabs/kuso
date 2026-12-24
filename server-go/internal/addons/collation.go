package addons

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// A rebuilt postgres image can ship another libc whose text sort order
// differs from the one the indexes were built with. Postgres only warns in
// its log; lookups then miss rows and unique indexes let duplicates in.

const (
	collationFirst = 15 * time.Minute
	collationEvery = 6 * time.Hour
	// annCollationWarned holds the databases already warned about.
	annCollationWarned = "kuso.sislelabs.com/collation-warned"
)

// collationSQL lists the databases built with another collation version than
// the running image has. The version functions exist since Postgres 15.
const collationSQL = `SELECT datname::text || ' (' || datcollversion || ' -> ' || coalesce(pg_database_collation_actual_version(oid), 'unknown') || ')'
FROM pg_database WHERE datallowconn AND NOT datistemplate AND datcollversion IS NOT NULL
AND datcollversion IS DISTINCT FROM pg_database_collation_actual_version(oid) ORDER BY 1`

// RunCollationWatch warns once about every Postgres addon whose image changed
// its sort order under existing indexes, and calls clean about every one with
// nothing to rebuild. Leader-gated.
func (s *Service) RunCollationWatch(ctx context.Context, logger *slog.Logger, warn func(project, addon, databases string), clean func(project, addon string)) {
	t := time.NewTimer(collationFirst)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		s.checkCollations(ctx, logger, warn, clean)
		t.Reset(collationEvery)
	}
}

func (s *Service) checkCollations(ctx context.Context, logger *slog.Logger, warn func(project, addon, databases string), clean func(project, addon string)) {
	list, err := s.Kube.ListKusoAddons(ctx, metav1.NamespaceAll)
	if err != nil {
		logger.Warn("collation check: list addons", "err", err)
		return
	}
	for i := range list {
		a := &list[i]
		if a.Spec.Kind != "postgres" || a.DeletionTimestamp != nil || a.Spec.UseInstanceAddon != "" || a.Spec.External != nil {
			continue
		}
		actx, cancel := context.WithTimeout(ctx, 30*time.Second)
		stale, err := s.staleCollations(actx, a.Namespace, a.Name)
		cancel()
		if err != nil {
			logger.Debug("collation check", "addon", a.Name, "err", err)
			continue
		}
		if stale == "" {
			clean(a.Spec.Project, a.Name)
		}
		if stale == a.Annotations[annCollationWarned] {
			continue
		}
		// Recorded first: a crash in between costs one warning, not one
		// every check.
		if _, err := s.Kube.UpdateKusoAddonWithRetry(ctx, a.Namespace, a.Name, func(cur *kube.KusoAddon) error {
			if stale == "" {
				delete(cur.Annotations, annCollationWarned)
			} else {
				metav1.SetMetaDataAnnotation(&cur.ObjectMeta, annCollationWarned, stale)
			}
			return nil
		}); err != nil {
			logger.Warn("collation check: record", "addon", a.Name, "err", err)
			continue
		}
		if stale != "" {
			logger.Warn("postgres sort order changed under existing indexes", "addon", a.Name, "databases", stale)
			warn(a.Spec.Project, a.Name, stale)
		}
	}
}

// staleCollations is the databases of a running addon whose collation version
// changed, "" for none.
func (s *Service) staleCollations(ctx context.Context, ns, fqn string) (string, error) {
	pod, user, err := s.postgresExecTarget(ctx, ns, fqn, "kuso")
	if err != nil {
		return "", err
	}
	p, err := s.Kube.Clientset.CoreV1().Pods(ns).Get(ctx, pod, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	ready := false
	for _, c := range p.Status.Conditions {
		ready = ready || (c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue)
	}
	if !ready {
		return "", fmt.Errorf("%s is not ready", pod)
	}
	out, stderr, err := s.execInPod(ctx, ns, pod, "postgres", []string{"env", pinnedSearchPath, "psql", "-X", "-U", user, "-d", "postgres", "-tAqc", collationSQL})
	if err != nil {
		return "", fmt.Errorf("%w: %s", err, stderr)
	}
	return strings.Join(strings.FieldsFunc(out, func(r rune) bool { return r == '\n' }), ", "), nil
}
