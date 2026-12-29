package health

import (
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/podreason"
)

// BadWorkload is one service environment or addon with a pod that can't
// run, as the crash watcher groups them (crashKey).
type BadWorkload struct {
	Namespace string
	Project   string
	// Service is the short service name; "" for an addon.
	Service string
	// EnvCR is the environment CR the pods belong to.
	EnvCR string
	// Addon is the addon CR name; "" for a service.
	Addon string
	// Reason is the pod's waiting reason (CrashLoopBackOff, ...), or
	// Unschedulable for a pod no node has room for.
	Reason string
	// SchedulerMessage is the scheduler's own words for an Unschedulable
	// pod ("0/3 nodes are available: 3 Insufficient memory.").
	SchedulerMessage string
	// OOM: the last run was killed for using too much memory.
	OOM bool
	// Serving: another pod of the same workload is Ready, so this is a
	// rollout that can't finish rather than an outage.
	Serving bool
	// Since is when the oldest bad pod was created.
	Since time.Time
}

// UnschedulableAfter is how long a pod may wait for a node before it
// counts as bad: a node often frees up within seconds (a terminating pod,
// a rollout's old replica going away).
const UnschedulableAfter = podreason.PlacementGrace

// podUnschedulable returns the scheduler's message for a pending pod no
// node has had room for since at least UnschedulableAfter ago.
func podUnschedulable(p *corev1.Pod, now time.Time) (string, bool) {
	if p.Status.Phase != corev1.PodPending || p.DeletionTimestamp != nil {
		return "", false
	}
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason == corev1.PodReasonUnschedulable {
			since := c.LastTransitionTime.Time
			if since.IsZero() {
				since = p.CreationTimestamp.Time
			}
			return strings.TrimSpace(c.Message), now.Sub(since) >= UnschedulableAfter
		}
	}
	return "", false
}

// BadWorkloads groups pods the way the crash alert does and returns the
// workloads with a pod that can't run, or that no node has had room for
// for UnschedulableAfter. Job pods are left out.
func BadWorkloads(pods []*corev1.Pod, now time.Time) []BadWorkload {
	byKey := map[string]*BadWorkload{}
	ready := map[string]bool{}
	for _, p := range pods {
		if ownedByJob(p) {
			continue
		}
		key := crashKey(p)
		if podReady(p) {
			ready[key] = true
		}
		reason, schedMsg := podBadReason(p), ""
		if reason == "" {
			msg, stuck := podUnschedulable(p, now)
			if !stuck {
				continue
			}
			reason, schedMsg = corev1.PodReasonUnschedulable, msg
		}
		created := p.CreationTimestamp.Time
		sig, _ := podTerminatedSignal(p)
		if b := byKey[key]; b != nil {
			if created.Before(b.Since) {
				b.Since = created
			}
			// A pod that runs and crashes says more than one still waiting
			// for a node.
			if b.Reason == corev1.PodReasonUnschedulable && schedMsg == "" && reason != corev1.PodReasonUnschedulable {
				b.Reason, b.SchedulerMessage, b.OOM = reason, "", sig == "OOMKilled"
			}
			continue
		}
		b := &BadWorkload{Namespace: p.Namespace, Project: p.Labels[kube.LabelProject], Reason: reason, SchedulerMessage: schedMsg, OOM: sig == "OOMKilled", Since: created}
		if addon := p.Labels["kuso.sislelabs.com/addon"]; addon != "" {
			b.Addon = addon
		} else {
			b.Service, b.EnvCR = podServiceShort(p), p.Labels["app.kubernetes.io/instance"]
		}
		byKey[key] = b
	}
	out := make([]BadWorkload, 0, len(byKey))
	for k, b := range byKey {
		b.Serving = ready[k]
		out = append(out, *b)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Project != b.Project {
			return a.Project < b.Project
		}
		return a.Service+a.EnvCR+a.Addon < b.Service+b.EnvCR+b.Addon
	})
	return out
}
