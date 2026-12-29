package podreason

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestForPod_NamesTheImagesArch(t *testing.T) {
	node := func(name, arch string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelArchStable: arch, corev1.LabelHostname: name}}}
	}
	in := func(key string, vals ...string) corev1.NodeSelectorRequirement {
		return corev1.NodeSelectorRequirement{Key: key, Operator: corev1.NodeSelectorOpIn, Values: vals}
	}
	defer nodeSource.Store(nil)
	for _, c := range []struct {
		name  string
		nodes []*corev1.Node
		exprs []corev1.NodeSelectorRequirement
		want  string
	}{
		{"no such CPU", []*corev1.Node{node("a", "arm64")}, []corev1.NodeSelectorRequirement{in(corev1.LabelArchStable, "amd64")}, "built for amd64, and this cluster only has arm64"},
		{"pinned to the wrong node", []*corev1.Node{node("a", "arm64"), node("b", "amd64")}, []corev1.NodeSelectorRequirement{in(corev1.LabelArchStable, "amd64"), in(corev1.LabelHostname, "a")}, "none of the nodes this may run on"},
		{"full, not the CPU", []*corev1.Node{node("a", "arm64"), node("b", "amd64")}, []corev1.NodeSelectorRequirement{in(corev1.LabelArchStable, "amd64")}, ""},
	} {
		SetNodeSource(func() []*corev1.Node { return c.nodes })
		is := ForPod(&corev1.Pod{
			Spec: corev1.PodSpec{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: c.exprs}}}}}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
				Message: "0/2 nodes are available: 1 Insufficient cpu, 1 node(s) didn't match Pod's node affinity/selector."}}},
		}, time.Now())
		if is == nil || is.Kind != KindUnschedulable {
			t.Fatalf("%s: %+v", c.name, is)
		}
		if c.want == "" && strings.Contains(is.Summary, "built for") || !strings.Contains(is.Summary, c.want) {
			t.Errorf("%s: %q", c.name, is.Summary)
		}
	}
}
