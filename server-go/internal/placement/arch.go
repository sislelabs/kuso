package placement

import (
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
)

// NodeArch is the node's CPU architecture in Go's names (amd64, arm64).
func NodeArch(n *corev1.Node) string {
	if a := n.Labels[corev1.LabelArchStable]; a != "" {
		return a
	}
	return n.Status.NodeInfo.Architecture
}

// ClusterArchs lists the distinct architectures of the cluster's nodes.
func ClusterArchs(nodes []corev1.Node) []string {
	return archsOf(nodes, func(*corev1.Node) bool { return true })
}

// Archs lists the architectures of the nodes an app with placement p can
// run on. A node that is only cordoned or down still counts: it is the
// hardware the placement means.
func Archs(p *kube.KusoPlacement, nodes []corev1.Node) []string {
	return archsOf(nodes, func(n *corev1.Node) bool {
		return Matches(p, n.Name, n.Labels) && !reserved(p, n)
	})
}

// reserved: the node carries a taint an app pod never tolerates, such as a
// dedicated build node's.
func reserved(p *kube.KusoPlacement, n *corev1.Node) bool {
	for _, t := range n.Spec.Taints {
		switch {
		case t.Effect == corev1.TaintEffectPreferNoSchedule, strings.HasPrefix(t.Key, "node.kubernetes.io/"):
		case p != nil && t.Key == "kuso.sislelabs.com/region" && p.Labels["region"] == t.Value:
		default:
			return true
		}
	}
	return false
}

func archsOf(nodes []corev1.Node, keep func(*corev1.Node) bool) []string {
	var out []string
	for i := range nodes {
		if a := NodeArch(&nodes[i]); a != "" && keep(&nodes[i]) {
			out = append(out, a)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
