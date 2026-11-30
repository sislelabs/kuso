package reconcilehealth

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func platformKinds(s *Scanner) map[Kind]Severity {
	out := map[Kind]Severity{}
	for _, iss := range s.platformIssues(context.Background(), "kuso") {
		out[iss.Kind] = iss.Severity
	}
	return out
}

// OPS-4/5/8: settings an upgrade leaves unsafe are reported (not paged)
// until the operator switches them, and drop out once they are.
func TestPlatformPosture(t *testing.T) {
	dep := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "kuso-buildkitd-x7k2p", Namespace: "kuso",
		Labels: map[string]string{"app.kubernetes.io/name": "kuso-buildkitd"}}}
	tlsOff := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kuso-buildkitd-tls", Namespace: "kuso"},
		Data: map[string][]byte{"enabled": []byte("false")}}

	t.Setenv("KUSO_HEARTBEAT_URL", "")
	t.Setenv("KUSO_K3S_AGENT_TOKEN", "")
	t.Setenv("KUSO_K3S_TOKEN", "server")
	s := &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset(dep, tlsOff)}}
	got := platformKinds(s)
	if got[KindBuildkitTLSOff] != SeverityWarning || got[KindK3sServerToken] != SeverityWarning || got[KindHeartbeatUnset] != SeverityInfo {
		t.Fatalf("unsafe install: %v", got)
	}

	// Agent token present but the server token still stored: info only.
	t.Setenv("KUSO_K3S_AGENT_TOKEN", "agent")
	if got := platformKinds(s); got[KindK3sServerToken] != SeverityInfo {
		t.Fatalf("server token stored beside agent token: %v", got)
	}

	tlsOn := tlsOff.DeepCopy()
	tlsOn.Data["enabled"] = []byte("true")
	t.Setenv("KUSO_HEARTBEAT_URL", "https://hc-ping.com/x")
	t.Setenv("KUSO_K3S_TOKEN", "")
	s = &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset(dep, tlsOn)}}
	if got := platformKinds(s); len(got) != 0 {
		t.Fatalf("safe install still flagged: %v", got)
	}

	// Nodes with public IPs, nothing blocking them.
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}, Status: corev1.NodeStatus{
		Addresses: []corev1.NodeAddress{{Type: corev1.NodeInternalIP, Address: "5.75.1.2"}}}}
	s = &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset(dep, tlsOn, n)}}
	if got := platformKinds(s); got[KindNodeIPsReachable] != SeverityWarning {
		t.Fatalf("exposed node IPs not flagged: %v", got)
	}
	t.Setenv("KUSO_BLOCK_NODE_IPS", "on")
	if got := platformKinds(s); len(got) != 0 {
		t.Fatalf("blocked node IPs still flagged: %v", got)
	}

	// No build daemon at all (nothing to authenticate): no TLS issue.
	s = &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset()}}
	if _, ok := platformKinds(s)[KindBuildkitTLSOff]; ok {
		t.Fatal("TLS issue without a buildkitd deployment")
	}
}
