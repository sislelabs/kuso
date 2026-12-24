package health

import (
	"context"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
	"kuso/server/internal/notify"
)

// Platform workloads carry no kuso project label, so checkPods never
// sees them: a crashlooping Traefik, an orphaned buildkitd or an OOMing
// registry used to page nobody. checkPlatform watches a fixed list.

// PlatformTarget is one platform workload. Either Deployment (its own
// selector is used) or Selector (for pods with no Deployment, e.g. the
// CNPG control-plane Postgres). Namespace "" means the kuso home ns.
type PlatformTarget struct {
	Component  string
	Namespace  string
	Deployment string
	Selector   string
	// Core: something stops working without it, so a Deployment scaled to
	// zero counts as down unless it carries IntentionallyOffAnnotation.
	// Non-core targets at zero are skipped.
	Core bool
	// CNPGCluster names the CNPG Cluster that owns a selector-only
	// target's pods: while that Cluster exists, zero pods means down
	// (CNPG deleted the instances and couldn't recreate them), not absent.
	CNPGCluster string
	// BuildNodes: runs on build nodes only, so it is not missing when the
	// cluster has none.
	BuildNodes bool
}

// IntentionallyOffAnnotation on a core platform Deployment marks a
// scale-to-zero as deliberate, so the watcher doesn't page on it.
const IntentionallyOffAnnotation = "kuso.sislelabs.com/intentionally-off"

// platformTargets mirrors the workloads platformharden hardens plus the
// kuso-owned ones in the home namespace. A workload that was never here is
// skipped, so optional components (pgbouncer, a Traefik that lives in
// kube-system instead of traefik) cost nothing; one that disappears pages.
var platformTargets = []PlatformTarget{
	{Component: "Traefik", Namespace: "traefik", Deployment: "traefik", Core: true},
	{Component: "Traefik", Namespace: "kube-system", Deployment: "traefik", Core: true},
	{Component: "kuso-server", Deployment: "kuso-server", Core: true},
	// One daemon per build node (DaemonSet). Builds route around a
	// daemon that isn't Ready, so this pages when none is Ready or one
	// crashloops; an install with every node opted out has no pods and
	// is skipped.
	{Component: "buildkitd", Selector: "app.kubernetes.io/name=kuso-buildkitd", BuildNodes: true},
	{Component: "registry", Deployment: "kuso-registry", Core: true},
	{Component: "activator", Deployment: "kuso-activator", Core: true},
	{Component: "Prometheus", Deployment: "kuso-prometheus", Core: true},
	{Component: "pgbouncer", Deployment: "kuso-pgbouncer", Core: true},
	{Component: "control-plane Postgres", Selector: "cnpg.io/cluster=kuso-postgres", CNPGCluster: "kuso-postgres"},
	{Component: "CNPG operator", Namespace: "cnpg-system", Deployment: "cnpg-controller-manager", Core: true},
	{Component: "CoreDNS", Namespace: "kube-system", Deployment: "coredns", Core: true},
	{Component: "kuso-operator", Namespace: "kuso-operator-system", Deployment: "kuso-operator-controller-manager", Core: true},
	{Component: "cert-manager", Namespace: "cert-manager", Deployment: "cert-manager", Core: true},
	{Component: "cert-manager-webhook", Namespace: "cert-manager", Deployment: "cert-manager-webhook", Core: true},
}

const (
	// PlatformCrashGrace: a crashloop / image-pull failure must persist
	// this long before paging. The first tick only opens the episode, so
	// a server roll mid-blip (or on upgrade) never pages on sight.
	PlatformCrashGrace = 2 * time.Minute
	// PlatformUnreadyGrace: no ready pod for this long pages. Longer than
	// a normal rollout or node drain reschedule.
	PlatformUnreadyGrace = 5 * time.Minute
	// platformOOMWindow / platformOOMCount: repeated OOM kills page even
	// when the pod comes back Ready between ticks (the 2026-10-08
	// Traefik OOM pattern).
	platformOOMWindow = 15 * time.Minute
	platformOOMCount  = 3
)

// platformEpisode is one target's open bad stretch.
type platformEpisode struct {
	badSince     time.Time
	alerted      bool
	healthySince time.Time
}

// platformKey identifies a target.
func (t PlatformTarget) key(home string) string {
	ns := t.Namespace
	if ns == "" {
		ns = home
	}
	return ns + "/" + t.Deployment + "/" + t.Selector
}

// platformObservation is one tick's verdict for a target.
type platformObservation struct {
	absent       bool // never here, or off on purpose
	missing      bool // no such workload (see resolveMissing)
	crash        string
	unready      bool
	ready        bool
	scaledToZero bool
}

// platformPending is an event checkPlatform owes plus how to undo the
// state change it implies if delivery fails, so the next tick retries.
type platformPending struct {
	key       string
	ep        *platformEpisode
	recovered bool
	event     notify.Event
}

func (w *Watcher) checkPlatform(ctx context.Context) {
	now := w.clock()
	home := w.Namespace
	if home == "" {
		home = "kuso"
	}
	w.mu.Lock()
	if w.platformSeen == nil {
		w.platformSeen = map[string]*platformEpisode{}
	}
	if w.platformOOMs == nil {
		w.platformOOMs = map[string][]time.Time{}
	}
	w.mu.Unlock()
	var pending []platformPending
	fine := map[string]bool{}
	all := observeAll(ctx, w.Kube, home)
	resolveMissing(ctx, w.Kube, all, home, w.noteSeen(ctx, all))
	for _, o := range all {
		t, ns, key, obs := o.t, o.ns, o.key, o.obs
		if o.err != nil {
			fine[t.Component] = false
			w.platformReadErr(ns, o.err)
			continue // unknown this tick: leave state alone
		}
		if len(o.pods) > 0 {
			if n := w.recordOOMs(key, o.pods, now); obs.crash == "" && n >= platformOOMCount {
				obs.crash = fmt.Sprintf("ran out of memory %d times in %d min", n, int(platformOOMWindow.Minutes()))
			}
		}
		w.mu.Lock()
		ep := w.platformSeen[key]
		bad := obs.crash != "" || obs.unready
		switch {
		case obs.absent:
			delete(w.platformSeen, key)
		case bad:
			if ep == nil {
				ep = &platformEpisode{badSince: now}
				w.platformSeen[key] = ep
			}
			ep.healthySince = time.Time{}
			grace, reason := PlatformUnreadyGrace, obs.reason()
			// No rollout looks like these.
			if obs.crash != "" || obs.missing || obs.scaledToZero {
				grace = PlatformCrashGrace
			}
			if !ep.alerted && now.Sub(ep.badSince) >= grace {
				ep.alerted = true
				e := notify.PlatformUnhealthy(t.Component, ns, reason, ep.badSince)
				e.Description = fmt.Sprintf("%s\nNext: `kuso get events --namespace %s`", reason, ns)
				pending = append(pending, platformPending{key: key, ep: ep, event: e})
			}
		case ep != nil && ep.alerted:
			if !obs.ready {
				ep.healthySince = time.Time{}
				break
			}
			if ep.healthySince.IsZero() {
				ep.healthySince = now
			}
			if now.Sub(ep.healthySince) >= RecoveryStableWindow {
				pending = append(pending, platformPending{key: key, ep: ep, recovered: true,
					event: notify.PlatformRecovered(t.Component, ep.healthySince.Sub(ep.badSince))})
				delete(w.platformSeen, key)
			}
		default:
			delete(w.platformSeen, key)
		}
		if before, seen := fine[t.Component]; !seen || before {
			fine[t.Component] = w.platformSeen[key] == nil && (obs.absent || obs.ready)
		}
		w.mu.Unlock()
	}
	w.platformFine = fine
	// State only sticks once the event is delivered (outbox row or the
	// direct fallback). When the control-plane DB is what's down, a
	// dropped page used to be final because alerted was already set.
	for _, p := range pending {
		if err := w.sendDurable(p.event); err == nil {
			continue
		}
		w.mu.Lock()
		if p.recovered {
			if _, reopened := w.platformSeen[p.key]; !reopened {
				w.platformSeen[p.key] = p.ep
			}
		} else if cur := w.platformSeen[p.key]; cur == p.ep {
			cur.alerted = false
		}
		w.mu.Unlock()
	}
}

// recordOOMs counts OOM-kill restarts seen since the previous tick and
// returns how many fell inside platformOOMWindow. A pod seen for the
// first time only seeds its restart count: restarts from before this
// process started (or before the pod was first seen) never count.
func (w *Watcher) recordOOMs(key string, pods []corev1.Pod, now time.Time) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.platformRestarts == nil {
		w.platformRestarts = map[string]int32{}
	}
	live := map[string]bool{}
	for i := range pods {
		p := &pods[i]
		for _, cs := range p.Status.ContainerStatuses {
			rk := key + "|" + string(p.UID) + "|" + p.Name + "|" + cs.Name
			live[rk] = true
			prev, seen := w.platformRestarts[rk]
			w.platformRestarts[rk] = cs.RestartCount
			if !seen || cs.RestartCount <= prev {
				continue
			}
			if t := cs.LastTerminationState.Terminated; t != nil && t.Reason == "OOMKilled" {
				for j := int32(0); j < cs.RestartCount-prev; j++ {
					w.platformOOMs[key] = append(w.platformOOMs[key], now)
				}
			}
		}
	}
	for rk := range w.platformRestarts {
		if strings.HasPrefix(rk, key+"|") && !live[rk] {
			delete(w.platformRestarts, rk)
		}
	}
	kept := w.platformOOMs[key][:0]
	for _, t := range w.platformOOMs[key] {
		if now.Sub(t) <= platformOOMWindow {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(w.platformOOMs, key)
		return 0
	}
	w.platformOOMs[key] = kept
	return len(kept)
}

// lastTermination describes a pod's most recent container exit.
func lastTermination(p *corev1.Pod) string {
	for _, cs := range p.Status.ContainerStatuses {
		if t := cs.LastTerminationState.Terminated; t != nil {
			if t.Reason != "" {
				return fmt.Sprintf("%s, code %d", t.Reason, t.ExitCode)
			}
			return fmt.Sprintf("code %d", t.ExitCode)
		}
	}
	return ""
}

// platformReadErr logs a read failure, once per namespace for RBAC
// denials (an install whose kuso-server role can't see that namespace
// would otherwise log every minute forever).
func (w *Watcher) platformReadErr(ns string, err error) {
	if !apierrors.IsForbidden(err) {
		w.Logger.Warn("health: platform workload read", "ns", ns, "err", err)
		return
	}
	w.mu.Lock()
	if w.platformForbidden == nil {
		w.platformForbidden = map[string]bool{}
	}
	first := !w.platformForbidden[ns]
	w.platformForbidden[ns] = true
	w.mu.Unlock()
	if first {
		w.Logger.Warn("health: platform workloads in this namespace are not visible to kuso-server; they are not watched", "ns", ns, "err", err)
	}
}

// platformPersisted maps alerted platform episodes to their start. They
// are persisted so a server roll during an outage neither re-pages nor
// loses the recovery. Caller holds w.mu.
func (w *Watcher) platformPersisted() map[string]time.Time {
	out := map[string]time.Time{}
	for k, ep := range w.platformSeen {
		if ep.alerted {
			out[k] = ep.badSince
		}
	}
	return out
}

// cnpgClusterExists reports whether the named CNPG Cluster exists in ns.
// Any read failure (no CRD, no grant, no dynamic client) reads as "no",
// which keeps the old absent behaviour on external-Postgres installs.
func cnpgClusterExists(ctx context.Context, k *kube.Client, ns, name string) bool {
	if name == "" || k.Dynamic == nil {
		return false
	}
	_, err := k.Dynamic.Resource(cnpgClusterGVR).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	return err == nil
}

var cnpgClusterGVR = schema.GroupVersionResource{Group: "postgresql.cnpg.io", Version: "v1", Resource: "clusters"}
