package addons

import (
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/podreason"
)

// Addon rollup states (status.state on the addon list). Additive wire
// contract, spellings frozen:
//
//	status.state       live | provisioning | degraded | failing | stuck | external
//	status.stateDetail human reason
//	status.pods        {ready, total} over the addon's live pods
//	status.neverStarted no container has run yet (the version may still change)
//	status.stuck       {reason, summary, message, since} when state=stuck
//
// The canvas, Health page and addon overview read these so a Deployed
// helm release with an unschedulable pod is never "Live" in one place
// and "Failing" in another.
const (
	addonStateLive         = "live"
	addonStateProvisioning = "provisioning"
	addonStateDegraded     = "degraded"
	addonStateFailing      = "failing"
	addonStateStuck        = "stuck"
	addonStateExternal     = "external"
)

type addonStateInput struct {
	External bool
	// Failed: ReleaseFailed/Irreconcilable=True; FailMessage is its text.
	Failed      bool
	FailMessage string
	Deployed    bool
	Ready       int
	Total       int
	// Young: every live pod may still be starting (podStarting).
	Young bool
	// Running is how long the newest not-ready container has been running.
	Running time.Duration
	Issue   *podreason.Issue
}

func deriveAddonState(in addonStateInput) (string, string) {
	switch {
	case in.External:
		return addonStateExternal, "Managed outside kuso"
	case in.Failed:
		if in.FailMessage != "" {
			return addonStateFailing, in.FailMessage
		}
		return addonStateFailing, "Helm release failed"
	case in.Total == 0 && in.Deployed:
		return addonStateFailing, "No pods running"
	case in.Total == 0:
		return addonStateProvisioning, "Waiting for the first pod"
	case in.Ready == in.Total:
		return addonStateLive, fmt.Sprintf("%d/%d pods ready", in.Ready, in.Total)
	case in.Issue != nil && in.Issue.Kind != podreason.KindCrashLoop:
		if in.Ready > 0 {
			return addonStateStuck, fmt.Sprintf("%s; %d/%d pods ready", in.Issue.Summary, in.Ready, in.Total)
		}
		return addonStateStuck, in.Issue.Summary
	case in.Ready == 0 && in.Young:
		return addonStateProvisioning, fmt.Sprintf("0/%d pods ready, starting", in.Total)
	case in.Ready == 0:
		if in.Issue != nil {
			return addonStateFailing, in.Issue.Summary
		}
		if in.Running >= time.Minute {
			return addonStateFailing, fmt.Sprintf("0/%d pods ready after running for %d min; its logs say why", in.Total, int(in.Running.Minutes()))
		}
		return addonStateFailing, fmt.Sprintf("0/%d pods ready", in.Total)
	}
	return addonStateDegraded, fmt.Sprintf("%d/%d pods ready", in.Ready, in.Total)
}

// WithLiveStatus stamps the rollup onto copies of the addons' status maps
// from the shared pod informer (no apiserver calls). A cold cache leaves
// the addons untouched and clients fall back to the helm conditions.
// Addons on a shared instance server have no pods of their own; their
// rollup is the shared server's (instanceTenantState).
func (s *Service) WithLiveStatus(list []kube.KusoAddon) []kube.KusoAddon {
	if s.Kube == nil || s.Kube.Cache == nil {
		return list
	}
	now := time.Now()
	for i := range list {
		a := &list[i]
		external := a.Spec.External != nil && (a.Spec.Pooler == nil || !a.Spec.Pooler.Enabled)
		if a.Spec.UseInstanceAddon != "" && !external {
			if state, detail, ok := s.instanceTenantState(a); ok {
				st := make(map[string]any, len(a.Status)+2)
				for k, v := range a.Status {
					st[k] = v
				}
				st["state"] = state
				st["stateDetail"] = detail
				a.Status = st
			}
			continue
		}
		in := addonStateInput{External: external}
		neverStarted := false
		in.Failed, in.FailMessage, in.Deployed = helmConditions(a.Status)
		if !external {
			pods, ok := s.Kube.Cache.ListPodsByInstance(a.Namespace, a.Name)
			if !ok {
				continue
			}
			live := make([]*corev1.Pod, 0, len(pods))
			in.Young = true
			unstarted := !a.Spec.HA
			for _, p := range pods {
				if p.DeletionTimestamp != nil ||
					p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
					continue
				}
				live = append(live, p)
				unstarted = unstarted && podNeverStarted(p)
				if podReady(p) {
					in.Ready++
				}
				starting, running := podStarting(p, now)
				in.Young = in.Young && starting
				in.Running = max(in.Running, running)
			}
			in.Total = len(live)
			neverStarted = unstarted && len(live) > 0
			in.Issue = podreason.Worst(live, now)
		}
		state, detail := deriveAddonState(in)
		st := make(map[string]any, len(a.Status)+4)
		for k, v := range a.Status {
			st[k] = v
		}
		st["state"] = state
		st["stateDetail"] = detail
		if !external {
			st["pods"] = map[string]any{"ready": in.Ready, "total": in.Total}
		}
		if neverStarted {
			st["neverStarted"] = true
		}
		if state == addonStateStuck && in.Issue != nil {
			stuck := map[string]any{"reason": in.Issue.Kind, "summary": in.Issue.Summary, "message": in.Issue.Message}
			if !in.Issue.Since.IsZero() {
				stuck["since"] = in.Issue.Since.UTC().Format(time.RFC3339)
			}
			st["stuck"] = stuck
		}
		a.Status = st
	}
	return list
}

// addonReadyGrace is how long a datastore's container may run before not
// being ready means it can't boot. First boots (initdb) take well under a
// minute; a longer crash recovery reads as failing, with its logs, until
// it finishes.
const addonReadyGrace = 3 * time.Minute

// podStarting reports whether a pod may simply still be starting, and how
// long its not-ready container has been running.
func podStarting(p *corev1.Pod, now time.Time) (bool, time.Duration) {
	if podReady(p) {
		return now.Sub(p.CreationTimestamp.Time) < podreason.StallAfter, 0
	}
	var running time.Duration
	restarts := int32(0)
	for _, cs := range p.Status.ContainerStatuses {
		restarts += cs.RestartCount
		if cs.State.Running != nil && !cs.Ready && !cs.State.Running.StartedAt.IsZero() {
			running = max(running, now.Sub(cs.State.Running.StartedAt.Time))
		}
	}
	starting := now.Sub(p.CreationTimestamp.Time) < podreason.StallAfter && running < addonReadyGrace && restarts < 3
	return starting, running
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// helmConditions reads the helm-operator conditions off an addon status.
func helmConditions(status map[string]any) (failed bool, message string, deployed bool) {
	conds, _ := status["conditions"].([]any)
	for _, raw := range conds {
		c, ok := raw.(map[string]any)
		if !ok || c["status"] != "True" {
			continue
		}
		switch c["type"] {
		case "ReleaseFailed", "Irreconcilable":
			failed = true
			if m, ok := c["message"].(string); ok && message == "" {
				message = m
			}
		case "Deployed":
			deployed = true
		}
	}
	return failed, message, deployed
}
