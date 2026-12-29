package kube

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
)

// TestRegistryHasNoIngressNetpol is the regression guard for the
// v0.22.x build/pull-breaking incident: a registry-ingress NetworkPolicy
// was added to stop tenant pods reaching the unauthenticated registry,
// but under k3s/kube-router it also blocked the KUBELET's image pull
// (ImagePullBackOff, "connection refused" on :5000) and the buildkit
// PUSH. The registry must have NO ingress NetworkPolicy — the tenant-pod
// control lives on the egress side (see TestProjectRegistryEgressIsBuildOnly).
func TestRegistryHasNoIngressNetpol(t *testing.T) {
	t.Parallel()
	raw := readRepoFile(t, "deploy", "registry.yaml")
	for _, doc := range strings.Split(raw, "\n---") {
		if strings.Contains(doc, "kind: NetworkPolicy") &&
			strings.Contains(doc, "kuso-registry-ingress") {
			t.Fatal("deploy/registry.yaml must NOT define a kuso-registry-ingress " +
				"NetworkPolicy — under kube-router it blocks kubelet pulls + buildkit " +
				"pushes. Restrict tenant-pod access via the project egress rule instead.")
		}
	}
}

// TestProjectRegistryEgressIsBuildOnly asserts the actual HIGH-4 control:
// the project NetworkPolicy's registry (and buildkit) egress rules are
// scoped to component=kusobuild pods, so a tenant app pod cannot egress to
// the registry. This is the CNI-agnostic, per-pod-enforced replacement for
// the removed ingress policy.
func TestProjectRegistryEgressIsBuildOnly(t *testing.T) {
	t.Parallel()
	raw := readRepoFile(t, "operator", "helm-charts", "kusoproject", "templates", "networkpolicy.yaml")
	// Split on the NetworkPolicy metadata.name markers so we can inspect
	// each rule's own body. The registry + buildkit egress rules must scope
	// to $buildPodSelector (component=kusobuild), not the whole-project
	// $projectSelector — else a tenant app pod could egress to the registry.
	for name, selector := range map[string]string{"allow-registry-egress": "registryPodSelector", "allow-buildkit-egress": "buildPodSelector"} {
		marker := ".Release.Name }}-" + name
		idx := strings.Index(raw, marker)
		if idx < 0 {
			t.Fatalf("%s rule not found in project networkpolicy template", name)
		}
		// The rule body runs from this metadata.name to the next document
		// separator ("---" that starts a line) or EOF.
		rest := raw[idx:]
		if sep := strings.Index(rest, "\n---"); sep >= 0 {
			rest = rest[:sep]
		}
		if !strings.Contains(rest, "toYaml $"+selector) {
			t.Errorf("%s must scope its podSelector to $%s "+
				"(component=kusobuild), else tenant app pods can reach the registry", name, selector)
		}
	}
}

// M1: on a registry still running without auth, a pod that can reach
// kuso-registry:5000 can overwrite any project's image. Only build pods
// whose user code runs inside buildkitd (Dockerfile, nixpacks) may reach
// it: their buildctl client checks the pushed digest. Static and
// buildpacks build pods run user code in the pod itself.
func TestProjectRegistryEgressExcludesUserCodeBuildPods(t *testing.T) {
	t.Parallel()
	pols := renderNetpols(t, "kusoproject", "p")
	registry := map[string]string{"app.kubernetes.io/name": "kuso-registry"}
	build := map[string]string{"kuso.sislelabs.com/project": "p", "app.kubernetes.io/component": "kusobuild"}
	userCode := map[string]string{"kuso.sislelabs.com/build-runs-user-code": "true"}
	for k, v := range build {
		userCode[k] = v
	}
	app := map[string]string{"kuso.sislelabs.com/project": "p", "kuso.sislelabs.com/service": "web"}
	for _, tc := range []struct {
		name string
		pod  map[string]string
		want bool
	}{{"dockerfile build", build, true}, {"static build", userCode, false}, {"app pod", app, false}} {
		if got := egressAdmits(t, pols, tc.pod, registry, 5000); got != tc.want {
			t.Errorf("%s reaches kuso-registry:5000 = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// egressAdmits evaluates the pod-selector peers (with or without a
// namespace selector) of every Egress policy that selects from.
func egressAdmits(t *testing.T, pols []networkingv1.NetworkPolicy, from, to map[string]string, port int32) bool {
	t.Helper()
	match := func(s *metav1.LabelSelector, l map[string]string) bool {
		sel, err := metav1.LabelSelectorAsSelector(s)
		if err != nil {
			t.Fatal(err)
		}
		return sel.Matches(labels.Set(l))
	}
	for i := range pols {
		if !match(&pols[i].Spec.PodSelector, from) {
			continue
		}
		for _, r := range pols[i].Spec.Egress {
			portOK := len(r.Ports) == 0
			for _, p := range r.Ports {
				if p.Port != nil && p.Port.IntVal == port {
					portOK = true
				}
			}
			if !portOK {
				continue
			}
			for _, p := range r.To {
				if p.PodSelector != nil && match(p.PodSelector, to) {
					return true
				}
			}
		}
	}
	return false
}

func readRepoFile(t *testing.T, parts ...string) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}
	repoRoot := filepath.Join(filepath.Dir(file), "..", "..", "..")
	b, err := os.ReadFile(filepath.Join(append([]string{repoRoot}, parts...)...))
	if err != nil {
		t.Fatalf("read %v: %v", parts, err)
	}
	return string(b)
}

// The buildkitd egress policy ships in deploy/buildkitd.yaml so the
// updater applies it (SEC-3/ISO-5). It must keep the registry reachable
// (push) while denying private ranges and the metadata endpoint.
func TestBuildkitdEgressPolicyShipsAndKeepsRegistry(t *testing.T) {
	t.Parallel()
	file := readRepoFile(t, "deploy", "buildkitd.yaml")
	i := strings.Index(file, "name: kuso-buildkitd-egress")
	if i < 0 {
		t.Fatal("kuso-buildkitd-egress must live in deploy/buildkitd.yaml so upgrades apply it")
	}
	raw := file[i:]
	for _, want := range []string{
		"app.kubernetes.io/name: kuso-registry", "port: 5000", "port: 53",
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "100.64.0.0/10",
		"policyTypes: [Egress]",
	} {
		if !strings.Contains(raw, want) {
			t.Errorf("buildkitd egress policy missing %q", want)
		}
	}
}
