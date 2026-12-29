package reconcilehealth

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// AG-M2: an unschedulable database and a node out of disk were "0 critical".
func TestScan_ReportsNodePressure(t *testing.T) {
	t.Parallel()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "rv-1"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
		{Type: corev1.NodeDiskPressure, Status: corev1.ConditionTrue, Message: "kubelet has disk pressure"}}}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRAddons: "KusoAddonList", kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList",
	})
	rep, err := (&Scanner{Kube: &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset(node)}}).Scan(context.Background(), "kuso")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Critical != 1 || rep.Issues[0].Kind != KindNodePressure || rep.Issues[0].Resource != "rv-1" {
		t.Errorf("report = %+v", rep)
	}
}

func TestPodsDownIssue(t *testing.T) {
	t.Parallel()
	now := time.Now()
	mk := func(name string, conds ...corev1.PodCondition) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: metav1.NewTime(now.Add(-time.Minute))},
			Status: corev1.PodStatus{Phase: corev1.PodPending, Conditions: conds}}
	}
	pending := mk("db-0", corev1.PodCondition{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/1 nodes are available: 1 Insufficient memory."})
	ready := mk("db-1", corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue})
	iss, ok := podsDownIssue("addon", "alpha", "postgres", "kuso", "alpha-db", []*corev1.Pod{pending}, now)
	if !ok || iss.Severity != SeverityCritical || !strings.Contains(iss.Summary, "unreserved memory") || !strings.Contains(iss.Detail, "db-0") && !strings.Contains(iss.Detail, "Insufficient") {
		t.Errorf("unschedulable: %+v %v", iss, ok)
	}
	if iss, ok := podsDownIssue("addon", "alpha", "postgres", "kuso", "alpha-db", []*corev1.Pod{pending, ready}, now); !ok || iss.Severity != SeverityWarning {
		t.Errorf("one of two: %+v %v", iss, ok)
	}
	if iss, ok := podsDownIssue("env", "alpha", "", "kuso", "alpha-web-production", []*corev1.Pod{mk("starting")}, now); ok {
		t.Errorf("a starting pod is not down: %+v", iss)
	}
	if _, ok := podsDownIssue("env", "alpha", "", "kuso", "alpha-web-production", nil, now); ok {
		t.Error("no pods (asleep) reported as down")
	}
}
