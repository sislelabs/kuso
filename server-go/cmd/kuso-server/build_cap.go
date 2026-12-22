package main

import (
	"context"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/buildkit"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// buildCapRefresh is how often the adaptive build cap is sized again.
const buildCapRefresh = 5 * time.Minute

// refreshBuildCap sizes the adaptive build cap to the cluster every
// buildCapRefresh until ctx ends.
func refreshBuildCap(ctx context.Context, svc *builds.Service, kc *kube.Client, home string, logger *slog.Logger) {
	t := time.NewTicker(buildCapRefresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			svc.SetAdaptiveCap(adaptiveBuildCap(ctx, kc, home, logger))
		}
	}
}

// envInt reads an env var as int with a fallback. Used for tunables
// that are days/hours/seconds with a sane default.
// adaptiveBuildCap returns the automatic cluster-wide concurrent-build
// cap: buildkit.DefaultBuildCap over the Ready nodes' allocatable CPU
// and the Ready build daemons (one per eligible node). Every build runs
// inside a daemon, so daemon capacity (daemons × max-parallelism × 2)
// is the ceiling; cluster CPU only lowers it on small boxes. The old
// CPU-only formula admitted up to 8 (unclamped: 40 on 20 nodes) builds
// into one 4-CPU daemon with 3 vertex slots.
//
// Best-effort: a node list error falls back to the daemon-capacity cap.
// An admin's explicit build.maxConcurrent / KUSO_BUILD_MAX_CONCURRENT
// still wins.
func adaptiveBuildCap(ctx context.Context, kc *kube.Client, home string, logger *slog.Logger) int {
	daemons, par := 1, buildkit.MaxParallelism()
	totalMilli := int64(0)
	readyCount := 0
	if kc != nil && kc.Clientset != nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		pods, err := kc.Clientset.CoreV1().Pods(home).List(lctx, metav1.ListOptions{LabelSelector: buildkit.PodLabel})
		cancel()
		if err != nil {
			logger.Warn("adaptive build cap: list build daemons", "err", err)
		} else {
			ptrs := make([]*corev1.Pod, len(pods.Items))
			for i := range pods.Items {
				ptrs[i] = &pods.Items[i]
			}
			daemons = max(1, len(buildkit.ReadyDaemons(ptrs)))
		}
	}
	if kc != nil && kc.Clientset != nil {
		lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		nodes, err := kc.Clientset.CoreV1().Nodes().List(lctx, metav1.ListOptions{})
		cancel()
		if err != nil {
			logger.Warn("adaptive build cap: list nodes", "err", err)
		} else {
			for i := range nodes.Items {
				n := &nodes.Items[i]
				// NotReady nodes would inflate the cap exactly when the
				// cluster is degraded.
				ready := false
				for _, c := range n.Status.Conditions {
					if c.Type == "Ready" && string(c.Status) == "True" {
						ready = true
						break
					}
				}
				if !ready {
					continue
				}
				readyCount++
				if cpu, ok := n.Status.Allocatable["cpu"]; ok {
					totalMilli += cpu.MilliValue()
				}
			}
		}
	}
	chosen := buildkit.DefaultBuildCap(totalMilli, daemons, par)
	logger.Info("adaptive build cap",
		"readyNodes", readyCount,
		"allocatableMilliCPU", totalMilli,
		"buildkitDaemons", daemons,
		"buildkitMaxParallelism", par,
		"cap", chosen)
	return chosen
}
