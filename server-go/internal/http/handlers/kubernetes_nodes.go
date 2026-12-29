package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"golang.org/x/sync/singleflight"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/nodeshape"
)

// Read-only views over the cluster nodes: list + per-node history.
// Lifecycle ops (join, validate, remove, label edits) live in
// kubernetes_node_lifecycle.go. The list-shape lives in
// internal/nodeshape/ — this file is just the adapter that gathers the
// kube inputs and hands them off.

// Nodes lists every cluster node with the bits the UI needs to show
// region/zone, roles, taint markers, Ready state, and live resource
// usage. Usage data comes from metrics-server via the raw REST API
// — we don't pull in the metrics client-go package because that
// would add ~20MB of vendored deps for a single map lookup.
func (h *KubernetesHandler) Nodes(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	ctx, cancel := kubeCtx(r)
	defer cancel()
	nodes, err := h.Kube.ListNodesOrLive(ctx)
	if err != nil {
		h.Logger.Error("list nodes", "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// Pod count per node — served from the shared Pod informer
	// (indexer keyed on Spec.NodeName). On a cold cache (server boot)
	// we fall back to a single cluster-wide LIST so the UI never sees
	// a transient zero-pods view.
	podsByNode, ok := h.Kube.Cache.PodCountsByNode()
	if !ok {
		allPods, _ := h.Kube.Clientset.CoreV1().Pods("").List(ctx, metav1.ListOptions{})
		podsByNode = map[string]int{}
		if allPods != nil {
			for _, p := range allPods.Items {
				// Completed Job pods don't use a pod slot; counting them
				// showed 137/110 on a node running 40.
				if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
					continue
				}
				podsByNode[p.Spec.NodeName]++
			}
		}
	}
	// Live CPU/memory from metrics-server. Failure is non-fatal —
	// metrics-server is optional in some clusters; we just leave
	// usage fields at 0 when it's unavailable.
	usage := nodeMetrics(ctx, h.Kube, nodes)
	out := nodeshape.BuildSummaries(nodes, podsByNode, usage)
	if requested, ok := h.Kube.Cache.PodRequestsByNode(); ok {
		for i := range out {
			r := requested[out[i].Name]
			out[i].CPURequestedMilli, out[i].MemRequestedBytes = r.CPUMilli, r.MemBytes
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// NodeHistory returns up-to-7-days of resource samples for a node so
// the UI can render CPU/RAM/Disk sparklines on the drill-down. The
// sampler goroutine writes one row per node per 30 min — see
// internal/nodemetrics. Empty array is a valid response (sampler
// hasn't ticked yet, or this node was just added).
func (h *KubernetesHandler) NodeHistory(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	if h.DB == nil {
		writeErr(w, http.StatusServiceUnavailable, "metrics history not wired")
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" {
		writeErr(w, http.StatusBadRequest, "node name required")
		return
	}
	// `since` defaults to 7 days; cap any user-supplied window at 7d
	// so we don't accidentally serve a denial-of-service-grade query.
	hours := 24 * 7
	if q := r.URL.Query().Get("hours"); q != "" {
		if v, err := strconv.Atoi(q); err == nil && v > 0 && v <= 24*7 {
			hours = v
		}
	}
	ctx, cancel := kubeCtx(r)
	defer cancel()
	rows, err := h.DB.ListNodeMetrics(ctx, name, time.Now().Add(-time.Duration(hours)*time.Hour))
	if err != nil {
		h.Logger.Error("node history", "node", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	// A node that was removed keeps its samples for a week.
	if len(rows) == 0 && h.Kube != nil && h.Kube.Clientset != nil {
		if _, err := h.Kube.Clientset.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			writeErr(w, http.StatusNotFound, "node not found")
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node":    name,
		"samples": rows,
	})
}

// nodeMetrics fetches metrics.k8s.io/v1beta1/nodes via the discovery
// REST client. Returns name → usage. Empty map on any failure —
// cluster monitoring shouldn't be a hard dependency for the nodes
// list (metrics-server is optional in some k3s installs).
// nodeMetrics returns per-node live usage, cached for nodeMetricsTTL.
//
// Every open admin tab asks for the nodes, so without a cache N viewers
// meant N reads of metrics-server and of every kubelet. metrics.k8s.io has
// no watch verb, so a TTL is the only option. An empty answer (nothing
// responded) is not cached — the caller renders zeros.
func nodeMetrics(ctx context.Context, kc *kube.Client, nodes []corev1.Node) map[string]nodeshape.Usage {
	if kc == nil || kc.Clientset == nil {
		return map[string]nodeshape.Usage{}
	}
	nodeMetricsCache.mu.RLock()
	e := nodeMetricsCache.entry
	nodeMetricsCache.mu.RUnlock()
	if e.usage != nil && time.Since(e.fetched) < nodeMetricsTTL {
		return e.usage
	}
	v, err, _ := nodeMetricsCache.sf.Do("nodes", func() (any, error) {
		nodeMetricsCache.mu.RLock()
		e := nodeMetricsCache.entry
		nodeMetricsCache.mu.RUnlock()
		if e.usage != nil && time.Since(e.fetched) < nodeMetricsTTL {
			return e.usage, nil
		}
		// Every waiter shares this fetch, so it must not die with the first
		// caller's request (a closed tab cancels it).
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), podMetricsFetchTimeout)
		defer cancel()
		u := fetchNodeMetrics(fetchCtx, kc, nodes)
		if len(u) == 0 {
			return u, nil
		}
		nodeMetricsCache.mu.Lock()
		nodeMetricsCache.entry = nodeMetricsEntry{usage: u, fetched: time.Now()}
		nodeMetricsCache.mu.Unlock()
		return u, nil
	})
	if err != nil {
		return map[string]nodeshape.Usage{}
	}
	if u, ok := v.(map[string]nodeshape.Usage); ok {
		return u
	}
	return map[string]nodeshape.Usage{}
}

// nodeMetricsTTL is about metrics-server's own scrape interval (15 s), so
// the cache at most doubles how old a reading is.
const nodeMetricsTTL = 15 * time.Second

type nodeMetricsEntry struct {
	usage   map[string]nodeshape.Usage
	fetched time.Time
}

var nodeMetricsCache = struct {
	mu    sync.RWMutex
	entry nodeMetricsEntry
	sf    singleflight.Group
}{}

// fetchNodeMetrics is the uncached read: CPU/memory from
// metrics.k8s.io, disk from each kubelet's /stats/summary. Each half is
// best-effort on its own; disk must not vanish because metrics-server
// is down. A node that doesn't answer keeps nodeshape's static fallback.
//
// Disk is not read off the node object: ephemeral-storage Capacity
// minus Allocatable is a fixed kubelet reservation and renders a
// constant ~5% however full the disk is.
func fetchNodeMetrics(ctx context.Context, kc *kube.Client, nodes []corev1.Node) map[string]nodeshape.Usage {
	out := fetchNodeCPUMem(ctx, kc)
	if kc == nil {
		return out
	}
	targets := make([]*corev1.Node, len(nodes))
	for i := range nodes {
		targets[i] = &nodes[i]
	}
	disks, _ := kc.NodeFilesystems(ctx, targets)
	for name, fs := range disks {
		u := out[name]
		u.DiskCapacityBytes = fs.CapacityBytes
		u.DiskAvailableBytes = fs.AvailableBytes
		out[name] = u
	}
	return out
}

func fetchNodeCPUMem(ctx context.Context, kc *kube.Client) map[string]nodeshape.Usage {
	out := map[string]nodeshape.Usage{}
	if kc == nil || kc.Clientset == nil {
		return out
	}
	rest := kc.Clientset.Discovery().RESTClient()
	if rest == nil {
		return out
	}
	mctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	body, err := rest.Get().AbsPath("/apis/metrics.k8s.io/v1beta1/nodes").DoRaw(mctx)
	if err != nil {
		return out
	}
	var resp struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Usage struct {
				CPU    string `json:"cpu"`    // "<n>n" or "<n>m" — we coerce to milli-CPU
				Memory string `json:"memory"` // "<n>Ki|Mi|Gi"
			} `json:"usage"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		return out
	}
	for _, it := range resp.Items {
		out[it.Metadata.Name] = nodeshape.Usage{
			CPUMilli: parseCPU(it.Usage.CPU),
			MemBytes: parseQuantity(it.Usage.Memory),
		}
	}
	return out
}

// NodeConsumers ranks what is using a node's CPU, RAM and disk right
// now, grouped by kuso service/addon/cron/build or, for non-kuso pods,
// by workload. Read from the node's kubelet /stats/summary on demand.
//
// local-path volumes report the whole root filesystem as their usage,
// so per-volume disk use is unknowable from the kubelet; the volumes
// pinned to the node come back with their allocated size instead and
// their data lands in disk.unattributed.
//
// GET /api/kubernetes/nodes/{name}/consumers
func (h *KubernetesHandler) NodeConsumers(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r) {
		return
	}
	name := chi.URLParam(r, "name")
	ctx, cancel := kubeCtx(r)
	defer cancel()
	node, err := h.Kube.Clientset.CoreV1().Nodes().Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		writeErr(w, http.StatusNotFound, "node not found")
		return
	}
	if err != nil {
		h.Logger.Error("node consumers: get node", "node", name, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal")
		return
	}
	sum, err := h.Kube.NodeUsage(ctx, node)
	if errors.Is(err, kube.ErrKubeletForbidden) {
		writeErr(w, http.StatusServiceUnavailable, "kuso-server is not allowed to read kubelet stats (needs nodes/stats get; apply deploy/server-go.yaml)")
		return
	}
	if err != nil {
		h.Logger.Warn("node consumers: kubelet summary", "node", name, "err", err)
		writeErr(w, http.StatusBadGateway, "kubelet stats unavailable for this node")
		return
	}
	podLookup := func(namespace, pod string) *corev1.Pod {
		if p, ok := h.Kube.Cache.GetPod(namespace, pod); ok {
			return p
		}
		return nil
	}
	pinned, err := h.listPinnedVolumes(ctx, name)
	if err != nil {
		h.Logger.Warn("node consumers: pinned volumes", "node", name, "err", err)
		pinned = nil
	}
	if pinned == nil {
		pinned = []PinnedVolume{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"node":      name,
		"at":        time.Now().UTC(),
		"consumers": nodeshape.BuildConsumers(sum, podLookup),
		"volumes":   pinned,
	})
}
