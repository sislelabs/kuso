// Package projectmetrics samples per-project pod CPU/memory every
// SampleInterval and writes one ProjectMetric row per project. The
// /settings/usage page joins these rows into the per-project cost
// rollup, which is the most useful breakdown — operators want to
// know "which app is eating my box," not "which node is hot."
//
// We pair this with the existing per-node sampler (nodemetrics)
// rather than replacing it: node samples drive sparklines on
// /settings/nodes and the cluster-wide capacity table, project
// samples drive attribution. Same 5min cadence, same 30-day
// retention, both pruned on each tick.
package projectmetrics

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/serverstate"
)

const (
	// SampleInterval matches nodemetrics. Aligned so both samplers
	// fire roughly together — a future "single-row-per-tick across
	// both tables" optimisation is straightforward if it becomes a
	// problem (currently the writes are tiny).
	SampleInterval = 5 * time.Minute
	// Retention is 30 days — longer than nodemetrics (7d) because the
	// /settings/usage page wants a 30-day cost projection. 30d × 288
	// samples × N projects is still trivial for Postgres.
	Retention = 30 * 24 * time.Hour
)

// Sampler runs as a single goroutine started by main.go alongside the
// nodemetrics sampler.
type Sampler struct {
	DB     *db.DB
	Kube   *kube.Client
	Logger *slog.Logger
}

// Run blocks until ctx is cancelled. The first sample is taken at once, or
// one interval after the newest stored one.
func (s *Sampler) Run(ctx context.Context) {
	if s == nil || s.DB == nil || s.Kube == nil {
		return
	}
	logger := s.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Info("projectmetrics sampler starting", "interval", SampleInterval, "retention", Retention)
	select {
	case <-ctx.Done():
		return
	case <-time.After(s.DB.NextSampleIn(ctx, db.ProjectSamples, SampleInterval)):
	}
	s.tick(ctx)
	serverstate.LoopHeartbeat(serverstate.LoopProjectMetrics)
	t := time.NewTicker(SampleInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			logger.Info("projectmetrics sampler stopping")
			return
		case <-t.C:
			s.tick(ctx)
			serverstate.LoopHeartbeat(serverstate.LoopProjectMetrics)
		}
	}
}

func (s *Sampler) tick(ctx context.Context) {
	sampleCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := s.sampleOnce(sampleCtx); err != nil {
		s.Logger.Warn("projectmetrics sample failed", "err", err)
	}
	pruneCtx, pcancel := context.WithTimeout(ctx, 5*time.Second)
	defer pcancel()
	if n, err := s.DB.PruneProjectMetricsOlderThan(pruneCtx, time.Now().Add(-Retention)); err != nil {
		s.Logger.Warn("projectmetrics prune failed", "err", err)
	} else if n > 0 {
		s.Logger.Debug("projectmetrics pruned", "rows", n)
	}
}

// sampleOnce builds a (pod → project) index from the kube Pod cache,
// queries metrics-server cluster-wide for pod usage, sums by project,
// and writes one row per project. Projects with zero pods this tick
// still get a zero-row so "project sleeping" is distinguishable from
// "project never existed" in the rollup.
func (s *Sampler) sampleOnce(ctx context.Context) error {
	if s.Kube.Clientset == nil {
		return errors.New("kube clientset not wired")
	}
	now := time.Now().UTC()

	// 1) Pod → project map, from the cluster-wide pod informer (live
	// LIST only on a cold cache). The project-label-exists selector
	// skips ingress controllers / cert-manager / etc.
	pods, err := s.Kube.ListProjectPods(ctx)
	if err != nil {
		return fmt.Errorf("list project pods: %w", err)
	}
	type podKey struct{ ns, name string }
	podProject := make(map[podKey]string, len(pods))
	knownProjects := make(map[string]struct{}, 16)
	for _, p := range pods {
		project := p.Labels[kube.LabelProject]
		if project == "" {
			continue
		}
		// Skip pods that aren't actually running — succeeded/failed
		// short-lived runs (builds, kusorun jobs) would otherwise
		// inflate the per-project total on the tick they completed.
		// metrics-server stops emitting usage for terminated pods
		// anyway, but the safety net keeps the math clean if a pod
		// is mid-termination.
		if p.Status.Phase != corev1.PodRunning {
			continue
		}
		podProject[podKey{p.Namespace, p.Name}] = project
		knownProjects[project] = struct{}{}
	}

	// 2) Cluster-wide pod metrics. metrics-server's
	// /apis/metrics.k8s.io/v1beta1/pods is cheap (one round-trip,
	// returns every pod in one shot). When it doesn't answer, write
	// nothing: a zero-usage row reads as "this project used nothing"
	// and drags the cost rollup down for the whole outage. A gap in the
	// series is the honest record (same as nodemetrics).
	usage, ok := s.podUsage(ctx)
	if !ok {
		s.Logger.Warn("projectmetrics: no metrics-server usage; skipped sample", "projects", len(knownProjects))
		return nil
	}

	// 3) Sum by project.
	type agg struct {
		cpuMilli int64
		memBytes int64
		pods     int
	}
	// Only projects with at least one sampled pod get a row: a project
	// whose running pods have no sample yet (just started) would
	// otherwise record a false zero.
	totals := make(map[string]*agg, len(knownProjects))
	for k, u := range usage {
		project, ok := podProject[k]
		if !ok {
			continue
		}
		a := totals[project]
		if a == nil {
			a = &agg{}
			totals[project] = a
		}
		a.cpuMilli += u.cpuMilli
		a.memBytes += u.memBytes
		a.pods++
	}

	// 4) Write one row per sampled project.
	for project, a := range totals {
		row := db.ProjectMetric{
			Project: project, Ts: now,
			CPUMilli: a.cpuMilli, MemBytes: a.memBytes,
			PodCount: a.pods,
		}
		if err := s.DB.InsertProjectMetric(ctx, row); err != nil {
			s.Logger.Warn("insert project metric", "project", project, "err", err)
		}
	}
	return nil
}

type podUsageVal struct {
	cpuMilli int64
	memBytes int64
}

// podUsage queries metrics.k8s.io/v1beta1/pods cluster-wide via the
// discovery REST client. Same shape as nodemetrics.metricsServerUsage
// (deliberate duplication — neither package should depend on the
// other and the parser is small).
//
// ok is false when metrics-server is missing, slow, or returned junk;
// the caller then skips the tick.
func (s *Sampler) podUsage(ctx context.Context) (map[struct{ ns, name string }]podUsageVal, bool) {
	out := map[struct{ ns, name string }]podUsageVal{}
	rest := s.Kube.Clientset.Discovery().RESTClient()
	if rest == nil {
		return out, false
	}
	mctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	body, err := rest.Get().AbsPath("/apis/metrics.k8s.io/v1beta1/pods").DoRaw(mctx)
	if err != nil {
		return out, false
	}
	var resp struct {
		Items []struct {
			Metadata struct {
				Name      string `json:"name"`
				Namespace string `json:"namespace"`
			} `json:"metadata"`
			Containers []struct {
				Usage struct {
					CPU    string `json:"cpu"`
					Memory string `json:"memory"`
				} `json:"usage"`
			} `json:"containers"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return out, false
	}
	for _, it := range resp.Items {
		var cpuMilli, memBytes int64
		for _, c := range it.Containers {
			cpuMilli += kube.CPUMilli(c.Usage.CPU)
			memBytes += kube.QuantityBytes(c.Usage.Memory)
		}
		out[struct{ ns, name string }{it.Metadata.Namespace, it.Metadata.Name}] = podUsageVal{
			cpuMilli: cpuMilli,
			memBytes: memBytes,
		}
	}
	return out, true
}
