package handlers

import (
	"cmp"
	"context"
	"time"

	"kuso/server/internal/builds"
)

// promotedCopyBuilds are the builds of the service's env-group copies that
// one of its envs runs or ran: promoting staging into production deploys
// the copy's build, which the service's own list doesn't hold, so its
// history showed no live build and no way back (H2). Best-effort: a read
// that fails leaves them out.
func (h *BuildsHandler) promotedCopyBuilds(ctx context.Context, project, service string, idx *builds.PromotionIndex, have []buildSummary) []buildSummary {
	copies, err := h.Svc.Copies(ctx, project, service)
	if err != nil {
		h.Logger.Warn("list builds: env-group copies", "project", project, "service", service, "err", err)
		return nil
	}
	byCopy := map[string][]buildSummary{}
	for _, c := range copies {
		raw, err := h.Svc.List(ctx, project, c)
		if err != nil {
			h.Logger.Warn("list builds: copy builds", "project", project, "copy", c, "err", err)
			continue
		}
		seen := map[string]bool{}
		for _, b := range raw {
			byCopy[c] = append(byCopy[c], toBuildSummary(b))
			seen[b.Name] = true
		}
		if h.DB == nil {
			continue
		}
		records, err := h.DB.ListBuildRecords(ctx, project, c, 0)
		if err != nil {
			h.Logger.Warn("list builds: copy archive read", "project", project, "copy", c, "err", err)
			continue
		}
		for _, rec := range records {
			if !seen[rec.BuildName] {
				byCopy[c] = append(byCopy[c], recordToSummary(rec))
			}
		}
	}
	return pickPromotedCopyBuilds(project, byCopy, idx, have)
}

// pickPromotedCopyBuilds keeps the copies' succeeded builds an env of the
// service is promoted to, runs, or ran, marked with the copy.
func pickPromotedCopyBuilds(project string, byCopy map[string][]buildSummary, idx *builds.PromotionIndex, have []buildSummary) []buildSummary {
	seen := map[string]bool{}
	for _, b := range have {
		seen[b.ID] = true
	}
	var out []buildSummary
	for c, list := range byCopy {
		repo := builds.ServiceRepo(project, c)
		for _, b := range list {
			if seen[b.ID] || b.Status != "succeeded" {
				continue
			}
			if len(idx.LiveEnvs(b.ID)) > 0 || idx.Served(repo, b.ImageTag) {
				b.PromotedFrom = c
				out = append(out, b)
				seen[b.ID] = true
			}
		}
	}
	return out
}

// mergeByTime puts extra into out, which is newest first, by when each
// build started.
func mergeByTime(out, extra []buildSummary) []buildSummary {
	at := func(b buildSummary) time.Time {
		t, _ := time.Parse(time.RFC3339, cmp.Or(b.StartedAt, b.CreatedAt))
		return t
	}
	for _, b := range extra {
		i := 0
		for i < len(out) && !at(out[i]).Before(at(b)) {
			i++
		}
		out = append(out[:i], append([]buildSummary{b}, out[i:]...)...)
	}
	return out
}
