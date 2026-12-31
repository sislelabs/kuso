package health

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Node disk fill, read from each kubelet's summary rather than from the
// NodeMetric rows in the control-plane Postgres: the disk that fills is
// often the one that Postgres (or its WAL) lives on. DiskPressure fires
// only once the kubelet is already evicting; this fires before that, when
// the kubelet's own cleanup can't keep up. Image cleanup starts at 85% and
// goes down to 80%, so passing DiskWarnPct is normal and staying there isn't.
// Local-path volumes (platform PVCs, Prometheus' emptyDir, addon data)
// grow into the node disk, so this is also where their growth shows up.

const (
	// nodeDiskCleanupChecks: consecutive checks (volumeCheckEvery minutes
	// apart, so half an hour) past DiskWarnPct before it pages. Cleanup has
	// run several times by then and had too little to delete.
	nodeDiskCleanupChecks = 4
	// Past nodeDiskCritPct there is no time to wait for that: k3s evicts at
	// 95%. Two checks, so the first one after a restart never pages.
	nodeDiskCritPct    = 92
	nodeDiskCritChecks = 2
	// nodeDiskClearPct sits just above where cleanup stops (80%), so an
	// alert cleanup resolves gets its all-clear.
	nodeDiskClearPct = 83
)

func (w *Watcher) readNodeDisks(ctx context.Context, nodes []*corev1.Node) map[string]kube.NodeFS {
	if w.nodeDisks != nil {
		return w.nodeDisks(ctx, nodes)
	}
	out, _ := w.Kube.NodeFilesystems(ctx, nodes)
	return out
}

// checkNodeDisks runs on the platform-volume cadence. onDisk lists, per
// node, the not-size-limited platform volumes found on it, so the alert
// can name them without blaming any one of them.
func (w *Watcher) checkNodeDisks(ctx context.Context, onDisk map[string][]string) {
	threshold := w.DiskWarnPct
	if threshold <= 0 {
		threshold = volumeWarnPct
	}
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	nodes, err := w.Kube.Clientset.CoreV1().Nodes().List(lctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	ptrs := make([]*corev1.Node, 0, len(nodes.Items))
	for i := range nodes.Items {
		ptrs = append(ptrs, &nodes.Items[i])
	}
	names := make(map[string]bool, len(ptrs))
	for _, n := range ptrs {
		names[n.Name] = true
	}
	w.clearGone(lctx, names)
	disks := w.readNodeDisks(lctx, ptrs)
	for _, n := range ptrs {
		fs, ok := disks[n.Name]
		if !ok || fs.CapacityBytes <= 0 {
			continue
		}
		used := fs.CapacityBytes - fs.AvailableBytes
		pct := int(used * 100 / fs.CapacityBytes)
		key := "node:" + n.Name + ":disk-fill"
		w.mu.Lock()
		if w.diskOver == nil {
			w.diskOver = map[string]int{}
		}
		fire, cleared := false, false
		switch {
		case pct >= threshold:
			w.diskOver[key]++
			need := nodeDiskCleanupChecks
			if pct >= nodeDiskCritPct {
				need = nodeDiskCritChecks
			}
			fire = !w.fired[key] && w.diskOver[key] >= need
			if fire {
				w.fired[key] = true
			}
		case pct < nodeDiskClearPct:
			delete(w.diskOver, key)
			cleared = w.fired[key]
			delete(w.fired, key)
		default:
			delete(w.diskOver, key)
		}
		w.mu.Unlock()
		// rule_id pairs the resolve with its fire, which is what closes the
		// row in "Needs attention".
		extra := map[string]string{"node": n.Name, "rule_id": nodeDiskRuleID(n.Name)}
		if cleared {
			if err := w.sendDurable(notify.AlertResolved(fmt.Sprintf("Node %s disk", n.Name),
				fmt.Sprintf("%s of %s used on %s (%d%%), under the %d%% all-clear line.", gib(used), gib(fs.CapacityBytes), n.Name, pct, nodeDiskClearPct),
				extra)); err != nil {
				w.mu.Lock()
				w.fired[key] = true
				w.mu.Unlock()
			}
			continue
		}
		if !fire {
			continue
		}
		body := fmt.Sprintf("%s of %s used on %s, and cleaning up unused images didn't bring it down. Free space or add disk: a full node evicts pods, and Postgres on it stops accepting writes.",
			gib(used), gib(fs.CapacityBytes), n.Name)
		if vols := onDisk[n.Name]; len(vols) > 0 {
			sort.Strings(vols)
			body += " Not size-limited volumes on this disk: " + strings.Join(vols, ", ") +
				". The reading is the whole disk, so check what is actually growing (container images, logs, volumes) before pruning one of them."
		}
		err := w.sendDurable(notify.AlertFired(
			fmt.Sprintf("Node %s disk %d%% full", n.Name, pct),
			body,
			"warn",
			extra,
		))
		if err != nil {
			// Not delivered (the outbox is in Postgres, maybe on this very
			// disk): retry on the next check rather than stay silent.
			w.mu.Lock()
			delete(w.fired, key)
			w.mu.Unlock()
		}
	}
}

// nodeDiskRuleID stands in for an alert rule's id on the built-in node
// disk alert.
func nodeDiskRuleID(node string) string { return "node-disk-fill:" + node }
