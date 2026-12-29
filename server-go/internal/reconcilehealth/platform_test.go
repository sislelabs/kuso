package reconcilehealth

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A component of kuso that is gone, scaled to zero or has no ready pod is in
// the report; the rest of the scan doesn't wait for the registry.
func TestPlatformDownInReport(t *testing.T) {
	t.Parallel()
	zero := int32(0)
	cs := fake.NewSimpleClientset(
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "kuso-registry", Namespace: "kuso"}, Spec: appsv1.DeploymentSpec{Replicas: &zero}},
		&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "kuso-activator", Namespace: "kuso"},
			Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"a": "b"}}}},
	)
	s := &Scanner{Kube: &kube.Client{Clientset: cs}, Settings: settings(`["kuso/kuso-pgbouncer/"]`)}
	var got []string
	for _, iss := range s.platformDown(context.Background(), "kuso") {
		if iss.Severity != SeverityCritical || iss.Detail == "" {
			t.Errorf("issue = %+v", iss)
		}
		got = append(got, iss.Resource)
	}
	if len(got) != 3 || !slices.Contains(got, "kuso-registry") || !slices.Contains(got, "kuso-activator") || !slices.Contains(got, "kuso-pgbouncer") {
		t.Errorf("down = %v", got)
	}
}

type settings string

func (s settings) GetSetting(context.Context, string) (string, error) { return string(s), nil }

type hangingProber struct{ calls atomic.Int32 }

func (p *hangingProber) ResolveTagDigest(ctx context.Context, _, _ string) (string, error) {
	p.calls.Add(1)
	<-ctx.Done()
	return "", ctx.Err()
}

func TestImageProbesGiveUpOnADeadRegistry(t *testing.T) {
	t.Parallel()
	h := &hangingProber{}
	p := &imageProbes{ImageProber: h, timeout: time.Millisecond}
	for range 50 {
		if _, err := p.ResolveTagDigest(context.Background(), "r", "t"); err == nil {
			t.Fatal("no error")
		}
	}
	if n := h.calls.Load(); n != imageProbeFailures {
		t.Errorf("%d probes sent to a registry that doesn't answer", n)
	}
}

func TestWorkloadMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	env := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
		Spec: kube.KusoEnvironmentSpec{Image: &kube.KusoImage{Repository: "r/web", Tag: "1"}}}
	s := &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset()}}
	if iss, ok := s.workloadMissing(ctx, env); !ok || iss.Severity != SeverityCritical {
		t.Errorf("deleted Deployment: %+v %v", iss, ok)
	}
	never := &kube.KusoEnvironment{ObjectMeta: env.ObjectMeta}
	if _, ok := s.workloadMissing(ctx, never); ok {
		t.Error("an env without an image")
	}
	s.Kube.Clientset = fake.NewSimpleClientset(&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: env.Name, Namespace: "kuso"}})
	if _, ok := s.workloadMissing(ctx, env); ok {
		t.Error("a deployed env")
	}
}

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
		Labels: map[string]string{"app.kubernetes.io/name": "kuso-buildkitd"}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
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

func TestPlatformAccessLogOff(t *testing.T) {
	traefik := func(args ...string) *Scanner {
		p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "traefik-0", Namespace: "traefik", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
			Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "traefik", Args: args}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning}}
		return &Scanner{Kube: &kube.Client{Clientset: fake.NewSimpleClientset(p)}}
	}
	if got := platformKinds(traefik("--ping=true")); got[KindAccessLogOff] != SeverityInfo {
		t.Errorf("access log off: %v", got)
	}
	if _, ok := platformKinds(traefik("--accesslog=true", "--accesslog.format=json"))[KindAccessLogOff]; ok {
		t.Error("reported with the access log on")
	}
	t.Setenv("KUSO_REQUEST_LOG", "off")
	if _, ok := platformKinds(traefik("--ping=true"))[KindAccessLogOff]; ok {
		t.Error("reported although collection was switched off on purpose")
	}
}
