// Package nodewatch detects node failures and reacts to them.
//
// Loop:
//   - Every Tick (default 1 min) list every cluster node.
//   - For each node track when its Ready condition last flipped.
//   - When NotReady persists past Threshold (default 5 min), cordon
//     the node and fire a notify "node.unreachable" event. Mark it
//     in our local set so we don't re-emit on every tick.
//   - When a previously-marked node transitions back to Ready,
//     uncordon (only if WE cordoned it) and fire "node.recovered".
//
// We never delete a node automatically — that's the operator's call
// from the /settings/nodes UI. Cordoning is reversible; deleting
// without explicit confirmation is the kind of thing that wakes
// people up at 3am.
package nodewatch

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
	"kuso/server/internal/pkgupdates"
	"kuso/server/internal/serverstate"
)

// plannedRebootGrace is how long a node mid host-patch reboot may stay
// NotReady before nodewatch pages (slow BIOS, fsck).
const plannedRebootGrace = 30 * time.Minute

const (
	// CordonAnnotation marks nodes that nodewatch cordoned itself, so
	// recovery can safely uncordon (and not stomp on a manual cordon).
	CordonAnnotation = "kuso.sislelabs.com/cordoned-by-nodewatch"
	// NotReadySinceAnnotation persists the moment a node first went
	// NotReady so the threshold survives a leader handover. Without
	// this, a new leader resets the 5-min counter on every failover —
	// a node that was 4:50 NotReady at handover gets another 5-min
	// grace window before nodewatch fires the alert.
	NotReadySinceAnnotation = "kuso.sislelabs.com/notready-since"
)

// Config tunes the loop. Zero values fall back to defaults.
type Config struct {
	Tick      time.Duration
	Threshold time.Duration
}

// DefaultTickInterval is the watcher's tick cadence when Config.Tick is
// unset. Exported so main.go can register nodewatch in the serverstate
// liveness registry at the cadence it beats. main.go constructs the
// Watcher with the zero-value Config, so this is the effective interval.
const DefaultTickInterval = 1 * time.Minute

func (c Config) tick() time.Duration {
	if c.Tick <= 0 {
		return DefaultTickInterval
	}
	return c.Tick
}

func (c Config) threshold() time.Duration {
	if c.Threshold <= 0 {
		return 5 * time.Minute
	}
	return c.Threshold
}

// Watcher polls Node conditions and fires events.
type Watcher struct {
	Kube   *kube.Client
	Notify *notify.Dispatcher
	Logger *slog.Logger
	Config Config

	mu sync.Mutex
	// notReadySince tracks the first observed NotReady moment per node.
	// Reset to zero when the node flips Ready. Used to compute
	// elapsed-NotReady and decide whether we've crossed the threshold.
	notReadySince map[string]time.Time
	// alerted records nodes we've already fired NodeUnreachable for so
	// we don't spam the webhook on every tick. Cleared when recovery
	// fires.
	alerted map[string]struct{}
	// unpaged are the nodes cordoned by this process whose page couldn't be
	// recorded yet.
	unpaged map[string]bool
	// reconciled: the last look at the open events found nothing to settle
	// at that time, so a quiet cluster needs no look every tick.
	reconciled time.Time
	// lastActivatorRebalance rate-limits rebalanceActivator.
	lastActivatorRebalance time.Time
}

// Run blocks until ctx is cancelled. Idempotent: re-running on the
// same cluster picks up state from existing node annotations.
func (w *Watcher) Run(ctx context.Context) {
	if w == nil || w.Kube == nil {
		return
	}
	if w.Logger == nil {
		w.Logger = slog.Default()
	}
	if w.notReadySince == nil {
		w.notReadySince = map[string]time.Time{}
	}
	if w.alerted == nil {
		w.alerted = map[string]struct{}{}
	}
	w.Logger.Info("nodewatch starting",
		"tick", w.Config.tick(),
		"threshold", w.Config.threshold())
	t := time.NewTicker(w.Config.tick())
	defer t.Stop()
	// Tick once up-front so a freshly-restarted server reconciles
	// state without waiting a full minute.
	w.tick(ctx)
	for {
		select {
		case <-ctx.Done():
			w.Logger.Info("nodewatch stopping")
			return
		case <-t.C:
			w.tick(ctx)
			serverstate.LoopHeartbeat(serverstate.LoopNodeWatch)
		}
	}
}

// pendingAction is a deferred kube/notify side effect produced by the
// state-machine pass under the lock. We collect them and dispatch
// after releasing w.mu so a slow kube apiserver can't pin the mutex
// for the full 15-second list-context timeout.
type pendingAction struct {
	kind string // "cordon" | "uncordon"
	node *corev1.Node
	emit notify.Event
	// downFor is the NotReady duration at emit time, kept so the cordon
	// card can be rebuilt with the post-unlock pod count.
	downFor time.Duration
	// noCordon: page only. No other node can take pods, so a cordon would
	// only keep a replacement kuso-server pod (the one thing that lifts
	// it) from being scheduled once the node is back.
	noCordon bool
}

func (w *Watcher) tick(ctx context.Context) {
	// Prefer the shared informer's local indexer — one cluster-wide
	// WATCH instead of a fresh LIST per tick. At 50+ nodes the LIST
	// was ~500ms of apiserver work per 30-sec tick; the informer
	// brings it to a microsecond map walk. Fall back to a live LIST
	// only when the cache isn't ready (cold-boot window).
	//
	// The objects the informer hands us are read-only pointers shared
	// with every other reader. We never mutate them — only the
	// in-process notReadySince/alerted maps and the cordon/uncordon
	// kube calls in the post-unlock action dispatcher.
	var nodes []*corev1.Node
	if w.Kube.Cache != nil {
		if cached, ok := w.Kube.Cache.ListNodes(); ok {
			nodes = cached
		}
	}
	if nodes == nil {
		listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		raw, err := w.Kube.Clientset.CoreV1().Nodes().List(listCtx, metav1.ListOptions{})
		if err != nil {
			w.Logger.Warn("nodewatch list nodes failed", "err", err)
			return
		}
		nodes = make([]*corev1.Node, len(raw.Items))
		for i := range raw.Items {
			nodes[i] = &raw.Items[i]
		}
	}
	now := time.Now().UTC()
	open := w.openRows(ctx, nodes, now)

	// Pure state-machine pass under the lock — no kube calls, no
	// Notify.Emit. We mutate w.notReadySince and w.alerted, recording
	// any cordon/uncordon/notify actions to apply after unlocking.
	var actions []pendingAction
	w.mu.Lock()
	seen := map[string]struct{}{}
	mayEvict := evictionHelps(nodes, now)
	room := false
	for _, n := range nodes {
		room = room || takesPods(n)
	}
	for _, n := range nodes {
		seen[n.Name] = struct{}{}
		ready := isReady(n)
		if ready {
			downFor := time.Duration(0)
			if first, ok := w.notReadySince[n.Name]; ok {
				downFor = now.Sub(first)
			}
			delete(w.notReadySince, n.Name)
			delete(w.unpaged, n.Name)
			_, was := w.alerted[n.Name]
			delete(w.alerted, n.Name)
			// Trigger uncordon when EITHER we alerted on this node in this
			// process's lifetime (was) OR the node still carries OUR durable
			// cordon marker. The marker is the restart-safe signal: after a
			// leader handover / server restart the in-memory `alerted` map is
			// empty, so a node that recovered while we were down would
			// otherwise stay cordoned forever. Keying off the persisted
			// annotation as well makes recovery idempotent and restart-safe.
			// uncordonIfOurs re-checks the live annotation, so enqueuing on a
			// cache-stale marker is harmless.
			carriesOurMarker := n.Annotations[CordonAnnotation] == "true"
			if was || carriesOurMarker {
				// After a handover the in-memory downtime is gone, but
				// the persisted NotReady-since marker still dates it, so
				// the recovery that answers the earlier unreachable page
				// is still announced. A bare cordon marker with no date
				// gets no card rather than a misleading 0s one.
				var emit notify.Event
				if !was {
					if v, perr := time.Parse(time.RFC3339, n.Annotations[NotReadySinceAnnotation]); perr == nil {
						downFor, was = now.Sub(v), true
					}
				}
				if was {
					emit = notify.NodeRecovered(n.Name, downFor)
				}
				actions = append(actions, pendingAction{
					kind: "uncordon", node: n, emit: emit,
				})
			}
			// Clear the persisted marker so a future flap doesn't see
			// stale "since" data.
			if _, has := n.Annotations[NotReadySinceAnnotation]; has {
				actions = append(actions, pendingAction{kind: "clear-notready-marker", node: n})
			}
			continue
		}
		// Independent of the cordon/page threshold below: the stateless
		// service pods on an unreachable node are rescheduled as soon as
		// the outage is unambiguous, not after the 5-min page window.
		if mayEvict && shouldEvict(n, now, evictAfter()) {
			actions = append(actions, pendingAction{kind: "evict", node: n})
		}
		first, ok := w.notReadySince[n.Name]
		if !ok {
			// Recover from the persisted annotation when present —
			// matters for leader handover, where in-memory state is
			// fresh but the cluster has seen this node NotReady for a
			// while already.
			if v := n.Annotations[NotReadySinceAnnotation]; v != "" {
				if parsed, perr := time.Parse(time.RFC3339, v); perr == nil {
					w.notReadySince[n.Name] = parsed.UTC()
					first = parsed.UTC()
					ok = true
				}
			}
			if !ok {
				w.notReadySince[n.Name] = now
				actions = append(actions, pendingAction{kind: "stamp-notready-marker", node: n, emit: notify.Event{}})
				continue
			}
		}
		if _, alreadyAlerted := w.alerted[n.Name]; alreadyAlerted {
			continue
		}
		// Paging again after a handover is noise. The open event says that a
		// previous leader paged for this outage; when it can't be read, our
		// cordon marker is the next best sign of it.
		if _, paged := open[unreachable(n.Name)]; paged || open == nil && n.Annotations[CordonAnnotation] == "true" && !w.unpaged[n.Name] {
			w.alerted[n.Name] = struct{}{}
			continue
		}
		threshold := w.Config.threshold()
		// A host-patch reboot (pkgupdates' cordon marker) is planned
		// downtime: give it room before paging, but still page if the
		// node never comes back.
		if n.Annotations[pkgupdates.CordonAnnotation] == "true" && threshold < plannedRebootGrace {
			threshold = plannedRebootGrace
		}
		if now.Sub(first) < threshold {
			continue
		}
		// We DO mark alerted optimistically here so subsequent ticks
		// don't pile up redundant cordon attempts during a slow kube
		// apiserver. The post-unlock dispatcher rolls back the alerted
		// flag on cordon failure to keep the original retry semantics.
		w.alerted[n.Name] = struct{}{}
		// downFor is computed at emit time so the card shows the actual
		// elapsed NotReady, not the static threshold (which would lie
		// for nodes that were already NotReady at leader handover).
		// affectedPods is filled in post-unlock by countPodsOnNode —
		// we don't make kube calls under the mutex.
		actions = append(actions, pendingAction{
			kind: "cordon", node: n, downFor: now.Sub(first), noCordon: !room,
			emit: notify.NodeUnreachable(n.Name, reasonFor(n), now.Sub(first), 0),
		})
	}
	for k := range w.notReadySince {
		if _, ok := seen[k]; !ok {
			delete(w.notReadySince, k)
		}
	}
	for k := range w.unpaged {
		if _, ok := seen[k]; !ok {
			delete(w.unpaged, k)
		}
	}
	for k := range w.alerted {
		if _, ok := seen[k]; !ok {
			delete(w.alerted, k)
		}
	}
	told := map[string]bool{}
	for n := range w.alerted {
		told[n] = true
	}
	w.mu.Unlock()

	// Dispatch deferred actions outside the lock. Any one of these can
	// block on a slow kube apiserver — that's fine now because nothing
	// else needs w.mu while we wait.
	uncordonFailed := map[string]bool{}
	for _, a := range actions {
		switch a.kind {
		case "cordon":
			if a.noCordon {
				// Nothing to do on the node; the page below still goes out.
			} else if err := w.cordon(ctx, a.node); err != nil {
				w.Logger.Warn("nodewatch cordon", "node", a.node.Name, "err", err)
				// Roll back the optimistic alerted mark so the next
				// tick retries.
				w.mu.Lock()
				delete(w.alerted, a.node.Name)
				w.mu.Unlock()
				continue
			}
			// Patch in the affected-pods count for the Discord card.
			// We compute this AFTER cordon (so the user sees the count
			// that matters — pods that were scheduled on the bad node).
			// Best-effort; a kube outage here just leaves the field off.
			if count := w.countPodsOnNode(ctx, a.node.Name); count > 0 {
				a.emit = notify.NodeUnreachable(a.node.Name, reasonFor(a.node), a.downFor, count)
			}
			// cordon() leaves an already-unschedulable node alone, so
			// don't claim we cordoned it.
			if a.node.Spec.Unschedulable && a.node.Annotations[CordonAnnotation] != "true" {
				a.emit.Description = strings.Replace(a.emit.Description,
					"auto-cordoned, new pods won't schedule here.",
					"already cordoned (not by kuso), new pods won't schedule here.", 1)
			} else if a.noCordon {
				a.emit.Description = strings.Replace(a.emit.Description,
					"auto-cordoned, new pods won't schedule here.",
					"not cordoned: no other node can take pods.", 1)
			}
			if pods, err := w.podsOnNode(ctx, a.node.Name); err == nil {
				a.emit.Description += addonGuidance(addonsOnNode(pods))
			}
			if err := w.Notify.EmitDurable(a.emit); err != nil {
				w.Logger.Warn("nodewatch notify (will retry next tick)", "node", a.node.Name, "err", err)
				w.mu.Lock()
				delete(w.alerted, a.node.Name)
				if w.unpaged == nil {
					w.unpaged = map[string]bool{}
				}
				w.unpaged[a.node.Name] = true
				w.mu.Unlock()
				continue
			}
			w.mu.Lock()
			delete(w.unpaged, a.node.Name)
			w.mu.Unlock()
		case "evict":
			w.evictStateless(ctx, a.node.Name)
		case "uncordon":
			if err := w.uncordonIfOurs(ctx, a.node); err != nil {
				// A transient uncordon failure must NOT be dropped silently —
				// the node stays cordoned with our marker intact. Because
				// recovery now keys off the persisted marker (not the
				// in-memory alerted map), the next tick re-observes the marker
				// on a Ready node and re-enqueues this uncordon automatically.
				// So we just log and skip the emit; the retry is structural.
				w.Logger.Warn("nodewatch uncordon (will retry next tick)", "node", a.node.Name, "err", err)
				uncordonFailed[a.node.Name] = true
				continue
			}
			// Only emit a "recovered" card when we assembled a real event —
			// a restart-driven uncordon (bare marker, no tracked downtime)
			// carries a zero Event we must not persist/fan-out.
			if a.emit.Type != "" {
				told[a.node.Name] = true
				if err := w.Notify.EmitDurable(a.emit); err != nil {
					w.Logger.Warn("nodewatch notify", "node", a.node.Name, "err", err)
					w.reconciled = time.Time{} // the open event closes later
				}
			}
		case "stamp-notready-marker":
			// Best-effort: failure here just means a leader handover
			// during this exact NotReady window resets the timer.
			ts := time.Now().UTC().Format(time.RFC3339)
			patch := []byte(fmt.Sprintf(
				`{"metadata":{"annotations":{%q:%q}}}`, NotReadySinceAnnotation, ts))
			if _, err := w.Kube.Clientset.CoreV1().Nodes().Patch(
				ctx, a.node.Name, types.MergePatchType, patch, metav1.PatchOptions{},
			); err != nil {
				w.Logger.Warn("nodewatch stamp notready-since", "node", a.node.Name, "err", err)
			}
		case "clear-notready-marker":
			// The retry's recovered card is dated from this marker, so
			// clearing it after a failed uncordon would make the retry silent.
			if uncordonFailed[a.node.Name] {
				continue
			}
			patch := []byte(fmt.Sprintf(
				`{"metadata":{"annotations":{%q:null}}}`, NotReadySinceAnnotation))
			if _, err := w.Kube.Clientset.CoreV1().Nodes().Patch(
				ctx, a.node.Name, types.MergePatchType, patch, metav1.PatchOptions{},
			); err != nil {
				w.Logger.Warn("nodewatch clear notready-since", "node", a.node.Name, "err", err)
			}
		}
	}
	w.closeOver(nodes, open, told, now)
	w.rebalanceActivator(ctx, nodes, now)
}

// cordon patches spec.unschedulable=true and stamps our annotation so
// the recovery path can tell our cordon from a manual one.
//
// Ownership contract: we stamp CordonAnnotation ONLY on a node WE
// actually transitioned unschedulable. A node that is already
// unschedulable was cordoned by someone/something else (an operator
// draining for maintenance, pkgupdates for a patch+reboot, a manual
// `kubectl cordon`). Claiming ownership of that pre-existing cordon
// would make recovery uncordon a node kuso never cordoned — silently
// undoing an operator's deliberate drain. So we leave an
// already-unschedulable node completely alone here (no spec patch, no
// marker); recovery's "only uncordon if WE cordoned" guard then
// correctly leaves it drained.
func (w *Watcher) cordon(ctx context.Context, n *corev1.Node) error {
	if n.Spec.Unschedulable {
		// Not ours to cordon (already unschedulable). Do NOT stamp the
		// ownership marker — otherwise recovery would uncordon a node we
		// never transitioned, breaking the ownership contract.
		return nil
	}
	patch := []byte(fmt.Sprintf(
		`{"spec":{"unschedulable":true},"metadata":{"annotations":{%q:"true"}}}`,
		CordonAnnotation))
	_, err := w.Kube.Clientset.CoreV1().Nodes().Patch(
		ctx, n.Name, types.MergePatchType, patch, metav1.PatchOptions{},
	)
	return err
}

// uncordonIfOurs only flips spec.unschedulable=false when we have our
// annotation on the node. If a human cordoned it for some other
// reason, we leave it alone.
//
// We re-fetch the node fresh (not the informer-cached `n`) before
// reading the annotation. The cache lags; under unlucky timing — a
// human running `kubectl annotate node X kuso.sislelabs.com/cordoned-
// by-nodewatch-` to claim ownership of a manual cordon, immediately
// followed by our recovery tick — the cached object would still show
// our annotation and we'd happily uncordon a node the operator
// expected to stay drained.
func (w *Watcher) uncordonIfOurs(ctx context.Context, n *corev1.Node) error {
	live, err := w.Kube.Clientset.CoreV1().Nodes().Get(ctx, n.Name, metav1.GetOptions{})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	if live.Annotations[CordonAnnotation] != "true" {
		return nil
	}
	// Patch removes the annotation by setting it to null in JSON
	// merge-patch semantics.
	patch := []byte(fmt.Sprintf(
		`{"spec":{"unschedulable":false},"metadata":{"annotations":{%q:null}}}`,
		CordonAnnotation))
	_, err = w.Kube.Clientset.CoreV1().Nodes().Patch(
		ctx, n.Name, types.MergePatchType, patch, metav1.PatchOptions{},
	)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	return nil
}

func isReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func reasonFor(n *corev1.Node) string {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue {
			if c.Message != "" {
				return c.Message
			}
			if c.Reason != "" {
				return c.Reason
			}
			return "node Ready=" + string(c.Status)
		}
	}
	return "no Ready condition reported"
}

// countPodsOnNode returns the number of non-terminated pods scheduled
// on the named node. Used by the cordon path to surface "X pods
// affected" on the Discord card. Best-effort: a kube outage here just
// yields 0 and the renderer omits the field.
//
// We skip Succeeded/Failed pods since they're no longer running —
// they don't represent live load that needs rescheduling. DaemonSet
// pods are counted, which matches how an operator thinks about
// "what's on this box."
func (w *Watcher) countPodsOnNode(ctx context.Context, nodeName string) int {
	if w == nil || w.Kube == nil || nodeName == "" {
		return 0
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pods, err := w.Kube.Clientset.CoreV1().Pods("").List(cctx, metav1.ListOptions{
		FieldSelector: "spec.nodeName=" + nodeName,
	})
	if err != nil {
		return 0
	}
	n := 0
	for i := range pods.Items {
		ph := pods.Items[i].Status.Phase
		if ph == corev1.PodSucceeded || ph == corev1.PodFailed {
			continue
		}
		n++
	}
	return n
}
