package podreason

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
)

// nodeSource lists the cluster's nodes. Newer schedulers say only
// "untolerated taint(s)"; the nodes say which.
var nodeSource atomic.Pointer[func() []*corev1.Node]

// SetNodeSource wires the node informer, once, at boot.
func SetNodeSource(list func() []*corev1.Node) { nodeSource.Store(&list) }

// nodeDown reports whether the node is known and not Ready, and since when.
func nodeDown(name string) (time.Time, bool) {
	src := nodeSource.Load()
	if src == nil || name == "" {
		return time.Time{}, false
	}
	for _, n := range (*src)() {
		if n.Name != name {
			continue
		}
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady {
				return c.LastTransitionTime.Time, c.Status != corev1.ConditionTrue
			}
		}
	}
	return time.Time{}, false
}

const genericTaint = "No node accepts the pod (every node is tainted)"

// taintSummary names the taints behind a pod no node tolerates.
func taintSummary() string {
	src := nodeSource.Load()
	if src == nil {
		return genericTaint
	}
	return taintSummaryFor((*src)())
}

func taintSummaryFor(nodes []*corev1.Node) string {
	for _, c := range []struct{ taint, text string }{
		{corev1.TaintNodeDiskPressure, "is low on disk and takes no new pods; free space on it"},
		{corev1.TaintNodeMemoryPressure, "is low on memory and takes no new pods"},
		{corev1.TaintNodePIDPressure, "is running too many processes and takes no new pods"},
		{corev1.TaintNodeUnreachable, "is unreachable"},
		{corev1.TaintNodeNotReady, "isn't ready"},
		{corev1.TaintNodeUnschedulable, "is cordoned"},
	} {
		if names := nodesWithTaint(nodes, c.taint); len(names) > 0 {
			return "Node " + strings.Join(names, ", ") + " " + c.text
		}
	}
	var taints []string
	for _, n := range nodes {
		for _, t := range n.Spec.Taints {
			if t.Effect != corev1.TaintEffectPreferNoSchedule {
				taints = append(taints, fmt.Sprintf("%s is tainted %s", n.Name, t.ToString()))
			}
		}
	}
	if len(taints) == 0 {
		return genericTaint
	}
	slices.Sort(taints)
	return "No node accepts the pod: " + strings.Join(taints, ", ")
}

func nodesWithTaint(nodes []*corev1.Node, key string) []string {
	var out []string
	for _, n := range nodes {
		if slices.ContainsFunc(n.Spec.Taints, func(t corev1.Taint) bool { return t.Key == key }) {
			out = append(out, n.Name)
		}
	}
	slices.Sort(out)
	return out
}

var (
	objectMissingRe = regexp.MustCompile(`^(secret|configmap) "([^"]+)" not found`)
	keyMissingRe    = regexp.MustCompile(`couldn't find key (\S+) in (Secret|ConfigMap) (?:[^/\s]+/)?(\S+)`)
)

// missingRef is the object (and key) a CreateContainerConfigError names.
type missingRef struct{ kind, name, key string }

func parseMissing(message string) (missingRef, bool) {
	if m := keyMissingRe.FindStringSubmatch(message); m != nil {
		return missingRef{kind: strings.ToLower(m[2]), name: m[3], key: m[1]}, true
	}
	if m := objectMissingRe.FindStringSubmatch(message); m != nil {
		return missingRef{kind: m[1], name: m[2]}, true
	}
	return missingRef{}, false
}

func (r missingRef) text() string {
	if r.key != "" {
		return fmt.Sprintf("the %s %s has no key %s", r.kind, r.name, r.key)
	}
	return fmt.Sprintf("the %s %s doesn't exist", r.kind, r.name)
}

// configSummary explains a CreateContainerConfigError of p's container,
// naming the variables that point at what is missing.
func configSummary(p *corev1.Pod, container, message string) string {
	miss, ok := parseMissing(message)
	if !ok {
		return Summarize("CreateContainerConfigError", message)
	}
	var vars []string
	for _, c := range append(slices.Clone(p.Spec.InitContainers), p.Spec.Containers...) {
		if c.Name != container {
			continue
		}
		for _, e := range c.Env {
			if e.ValueFrom == nil {
				continue
			}
			if r := e.ValueFrom.SecretKeyRef; r != nil && miss.matches("secret", r.Name, r.Key) {
				vars = append(vars, e.Name)
			}
			if r := e.ValueFrom.ConfigMapKeyRef; r != nil && miss.matches("configmap", r.Name, r.Key) {
				vars = append(vars, e.Name)
			}
		}
	}
	switch len(vars) {
	case 0:
		return Summarize("CreateContainerConfigError", message)
	case 1:
		return fmt.Sprintf("The variable %s can't be set: %s", vars[0], miss.text())
	}
	return fmt.Sprintf("The variables %s can't be set: %s", strings.Join(vars, ", "), miss.text())
}

func (r missingRef) matches(kind, name, key string) bool {
	return r.kind == kind && r.name == name && (r.key == "" || r.key == key)
}
