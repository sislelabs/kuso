package reconcilehealth

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/podreason"
)

// The scan judged helm releases only, so a database whose pod was evicted
// or unschedulable counted as healthy.
const (
	KindPodsDown     Kind = "pods_down"
	KindNodePressure Kind = "node_pressure"
	KindNodeNotReady Kind = "node_not_ready"
)

// podsDown reports a release whose pods can't run. typ is "addon" or
// "env". Pods only still starting, and releases with none (asleep,
// stopped, external), report nothing.
func (s *Scanner) podsDown(typ, project, addonKind, ns, name string) (Issue, bool) {
	if s.Kube == nil || s.Kube.Cache == nil {
		return Issue{}, false
	}
	pods, ok := s.Kube.Cache.ListPodsByInstance(ns, name)
	if !ok {
		return Issue{}, false
	}
	return podsDownIssue(typ, project, addonKind, ns, name, pods, time.Now())
}

func podsDownIssue(typ, project, addonKind, ns, name string, pods []*corev1.Pod, now time.Time) (Issue, bool) {
	is := podreason.Worst(pods, now)
	if is == nil {
		return Issue{}, false
	}
	ready := 0
	for _, p := range pods {
		if owner := metav1.GetControllerOf(p); owner != nil && owner.Kind == "Job" {
			continue
		}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
				ready++
			}
		}
	}
	out := Issue{
		Resource: name, Namespace: ns, Project: project, Type: typ, AddonKind: addonKind,
		Kind: KindPodsDown, Severity: SeverityCritical,
		Summary: fmt.Sprintf("Not running: %s", is.Summary),
		Detail:  "pod " + is.Pod + ": " + is.Message,
		Action:  ActionNone,
	}
	if is.Pod == "" {
		out.Detail = is.Message
	}
	if ready > 0 {
		out.Severity = SeverityWarning
		out.Summary = fmt.Sprintf("%d pod(s) serving, another can't run: %s", ready, is.Summary)
	}
	return out, true
}

// nodeIssues reports nodes that are down or evicting pods.
func (s *Scanner) nodeIssues(ctx context.Context) []Issue {
	if s.Kube == nil {
		return nil
	}
	nodes, ok := s.Kube.Cache.ListNodes()
	if !ok {
		if s.Kube.Clientset == nil {
			return nil
		}
		list, err := s.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil
		}
		for i := range list.Items {
			nodes = append(nodes, &list.Items[i])
		}
	}
	var out []Issue
	for _, n := range nodes {
		out = append(out, classifyNode(n)...)
	}
	return out
}

func classifyNode(n *corev1.Node) []Issue {
	var out []Issue
	for _, c := range n.Status.Conditions {
		iss := Issue{Resource: n.Name, Type: "node", Kind: KindNodePressure, Severity: SeverityCritical, Action: ActionNone,
			Detail: c.Message}
		switch {
		case c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue:
			iss.Kind, iss.Summary = KindNodeNotReady, "Node isn't ready"
		case c.Type == corev1.NodeDiskPressure && c.Status == corev1.ConditionTrue:
			iss.Summary = "Node is low on disk: pods are evicted and no new ones start"
			iss.Fix = "Free disk on the node. kuso node cleanup removes finished pods and jobs; unused images go with the next registry and kubelet clean-up."
		case c.Type == corev1.NodeMemoryPressure && c.Status == corev1.ConditionTrue:
			iss.Summary = "Node is low on memory: pods are evicted and no new ones start"
		case c.Type == corev1.NodePIDPressure && c.Status == corev1.ConditionTrue:
			iss.Summary = "Node is out of process ids: pods are evicted and no new ones start"
		default:
			continue
		}
		out = append(out, iss)
	}
	return out
}
