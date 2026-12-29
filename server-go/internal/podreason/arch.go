package podreason

import (
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// imageArchs are the CPU architectures p is limited to: kuso's charts put
// what the image was built for there.
func imageArchs(p *corev1.Pod) []string {
	if a := p.Spec.NodeSelector[corev1.LabelArchStable]; a != "" {
		return []string{a}
	}
	if p.Spec.Affinity == nil || p.Spec.Affinity.NodeAffinity == nil || p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return nil
	}
	for _, t := range p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms {
		for _, e := range t.MatchExpressions {
			if e.Key == corev1.LabelArchStable && e.Operator == corev1.NodeSelectorOpIn {
				return e.Values
			}
		}
	}
	return nil
}

func nodeArch(n *corev1.Node) string {
	if a := n.Labels[corev1.LabelArchStable]; a != "" {
		return a
	}
	return n.Status.NodeInfo.Architecture
}

// archSummary explains a pod no node accepts because of its image's CPU
// architecture, "" when that isn't what is in the way.
func archSummary(p *corev1.Pod) string {
	archs, src := imageArchs(p), nodeSource.Load()
	if len(archs) == 0 || src == nil {
		return ""
	}
	var have []string
	otherwise, both := false, false
	for _, n := range (*src)() {
		a := nodeArch(n)
		if a == "" {
			continue
		}
		have = append(have, a)
		runs, fits := slices.Contains(archs, a), fitsApartFromArch(p, n)
		both = both || (runs && fits)
		otherwise = otherwise || (fits && !runs)
	}
	if both || !otherwise {
		return ""
	}
	slices.Sort(have)
	have = slices.Compact(have)
	built := strings.Join(archs, " and ")
	if !slices.ContainsFunc(archs, func(a string) bool { return slices.Contains(have, a) }) {
		return fmt.Sprintf("The image is built for %s, and this cluster only has %s nodes", built, strings.Join(have, " and "))
	}
	return fmt.Sprintf("The image is built for %s, and none of the nodes this may run on has that CPU; change where it runs, or deploy an image built for those nodes", built)
}

// fitsApartFromArch checks the node selector and the required affinity's
// terms, leaving out the architecture.
func fitsApartFromArch(p *corev1.Pod, n *corev1.Node) bool {
	for k, v := range p.Spec.NodeSelector {
		if k != corev1.LabelArchStable && n.Labels[k] != v {
			return false
		}
	}
	if p.Spec.Affinity == nil || p.Spec.Affinity.NodeAffinity == nil || p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution == nil {
		return true
	}
	return slices.ContainsFunc(p.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms, func(t corev1.NodeSelectorTerm) bool {
		for _, e := range t.MatchExpressions {
			v, has := n.Labels[e.Key]
			switch {
			case e.Key == corev1.LabelArchStable:
			case e.Operator == corev1.NodeSelectorOpExists && !has,
				e.Operator == corev1.NodeSelectorOpIn && !slices.Contains(e.Values, v):
				return false
			}
		}
		return true
	})
}

// noArchVariant is containerd's answer when an image has no build for the
// node's CPU.
func noArchVariant(message string) bool {
	return strings.Contains(message, "no match for platform in manifest") || strings.Contains(message, "no matching manifest for ")
}
