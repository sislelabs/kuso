package builds

import (
	"context"
	"sort"
	"time"

	"kuso/server/internal/kube"
)

// QueuePositions returns each queued build's 1-based place in the
// cluster-wide build queue, keyed by CR name: the order dispatchQueued would
// start them in if every build took equally long. Builds waiting for CI come
// after those.
//
// Best-effort: a namespace whose list fails is skipped. Callers treat a
// missing entry as "unknown" and omit the position.
func (s *Service) QueuePositions(ctx context.Context) map[string]int {
	waiting, _ := s.waitingProjects(ctx, s.ScanNamespaces(ctx))
	out := map[string]int{}
	for round := 0; ; round++ {
		any := false
		for i := range waiting {
			if order := waiting[i].order(); round < len(order) {
				out[order[round].Name] = len(out) + 1
				any = true
			}
		}
		if !any {
			break
		}
	}
	for _, b := range s.queuedBuilds(ctx, s.ScanNamespaces(ctx)) {
		if _, ok := out[b.Name]; !ok {
			out[b.Name] = len(out) + 1
		}
	}
	return out
}

// QueueBacklog reports how many builds wait in the cluster-wide queue and
// when the oldest was created (zero when none). Feeds the health
// watcher's backlog alert (SCL-3): the cap is daemon capacity, so a
// long queue means builds need more daemons, not more patience.
func (s *Service) QueueBacklog(ctx context.Context) (int, time.Time) {
	queued := s.queuedBuilds(ctx, s.ScanNamespaces(ctx))
	var oldest time.Time
	if len(queued) > 0 {
		oldest = queued[0].CreationTimestamp.Time
	}
	return len(queued), oldest
}

// queuedBuilds lists the queue, oldest first, CI-gated builds included.
func (s *Service) queuedBuilds(ctx context.Context, namespaces []string) []kube.KusoBuild {
	var queued []kube.KusoBuild
	for _, ns := range namespaces {
		raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{LabelBuildState: "queued"})
		if err != nil {
			continue
		}
		queued = append(queued, raw...)
	}
	sort.SliceStable(queued, func(i, j int) bool { return queuedBefore(&queued[i], &queued[j]) })
	return queued
}
