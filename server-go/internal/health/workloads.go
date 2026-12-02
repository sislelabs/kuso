package health

import (
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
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
	// Reason is the pod's waiting reason (CrashLoopBackOff, ...).
	Reason string
	// OOM: the last run was killed for using too much memory.
	OOM bool
	// Serving: another pod of the same workload is Ready, so this is a
	// rollout that can't finish rather than an outage.
	Serving bool
	// Since is when the oldest bad pod was created.
	Since time.Time
}

// BadWorkloads groups pods the way the crash alert does and returns the
// workloads with a pod that can't run. Job pods are left out.
func BadWorkloads(pods []*corev1.Pod) []BadWorkload {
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
		reason := podBadReason(p)
		if reason == "" {
			continue
		}
		created := p.CreationTimestamp.Time
		if b := byKey[key]; b != nil {
			if created.Before(b.Since) {
				b.Since = created
			}
			continue
		}
		sig, _ := podTerminatedSignal(p)
		b := &BadWorkload{Namespace: p.Namespace, Project: p.Labels[kube.LabelProject], Reason: reason, OOM: sig == "OOMKilled", Since: created}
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
