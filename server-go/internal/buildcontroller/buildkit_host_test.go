package buildcontroller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/buildkit"
	"kuso/server/internal/kube"
)

func TestBuildkitHostDialsTheProjectsReadyDaemon(t *testing.T) {
	t.Parallel()
	daemon := func(name, ns, node, ip string, ready bool) *corev1.Pod {
		st := corev1.ConditionTrue
		if !ready {
			st = corev1.ConditionFalse
		}
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/name": "kuso-buildkitd"}},
			Spec:       corev1.PodSpec{NodeName: node},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip,
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}},
		}
	}
	bk := func(project string) *kube.KusoBuild {
		return &kube.KusoBuild{Spec: kube.KusoBuildSpec{Project: project, Service: project + "-web"}}
	}
	ctx := context.Background()
	s := &Service{Kube: &kube.Client{Clientset: fake.NewClientset()}, Namespace: "kuso"}
	if got, node, _, _ := s.buildkitHost(ctx, bk("shop")); got != buildkit.DefaultHost || node != "" {
		t.Fatalf("no daemons: %q on %q, want the Service and no node", got, node)
	}

	s.Kube.Clientset = fake.NewClientset(
		daemon("bk-a", "kuso", "node-a", "10.42.1.3", true),
		daemon("bk-b", "kuso", "node-b", "10.42.2.3", false),
		daemon("bk-x", "other-ns", "node-c", "10.42.3.3", true),
	)
	for i := range 30 {
		p := fmt.Sprintf("p%d", i)
		if got, node, _, _ := s.buildkitHost(ctx, bk(p)); got != "tcp://10.42.1.3:1234" || node != "node-a" {
			t.Fatalf("%s: got %q on %q, want the only Ready daemon in the home namespace", p, got, node)
		}
	}

	s.Kube.Clientset = fake.NewClientset(
		daemon("bk-a", "kuso", "node-a", "10.42.1.3", true),
		daemon("bk-b", "kuso", "node-b", "10.42.2.3", true),
	)
	want, _ := buildkit.Pick("shop", []buildkit.Daemon{{Node: "node-a", IP: "10.42.1.3"}, {Node: "node-b", IP: "10.42.2.3"}})
	if got, node, _, _ := s.buildkitHost(ctx, bk("shop")); got != want.Host() || node != want.Node {
		t.Fatalf("got %q on %q, want the project's rendezvous pick %q on %q", got, node, want.Host(), want.Node)
	}
}

// BuildKit builds for its own node's CPU, so on a mixed cluster the daemon
// has to be on a node like the ones the service runs on.
func TestBuildkitHostFollowsTheServicesArch(t *testing.T) {
	ctx := context.Background()
	node := func(name, arch string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{corev1.LabelArchStable: arch, corev1.LabelHostname: name}}}
	}
	cp := node("cp", "amd64")
	cp.Labels["node-role.kubernetes.io/control-plane"] = "true"
	daemon := func(node, ip string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "bk-" + node, Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/name": "kuso-buildkitd"}},
			Spec:       corev1.PodSpec{NodeName: node},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
	}
	env := func(mut func(*kube.KusoEnvironment)) *kube.KusoEnvironment {
		e := &kube.KusoEnvironment{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-web-production", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "shop", kube.LabelService: "web"}},
			Spec:       kube.KusoEnvironmentSpec{Project: "shop", Service: "shop-web", Kind: "production", Branch: "main"},
		}
		mut(e)
		return e
	}
	runs := func(arch string) func(*kube.KusoEnvironment) {
		return func(e *kube.KusoEnvironment) {
			e.Spec.Image = &kube.KusoImage{Repository: "r/shop/web", Tag: "v1"}
			e.Spec.Image.SetArchs([]string{arch})
		}
	}
	both := []*corev1.Pod{daemon("amd", "10.0.0.1"), daemon("arm", "10.0.0.2")}
	for _, c := range []struct {
		name    string
		env     *kube.KusoEnvironment
		daemons []*corev1.Pod
		want    string
		err     string
	}{
		{"runs on arm64", env(runs("arm64")), both, "arm", ""},
		{"runs on amd64", env(runs("amd64")), both, "amd", ""},
		{"never deployed: like the control plane", env(func(*kube.KusoEnvironment) {}), both, "amd", ""},
		{"placed on the arm64 node", env(func(e *kube.KusoEnvironment) { e.Spec.Placement = &kube.KusoPlacement{Nodes: []string{"arm"}} }), both, "arm", ""},
		{"placed on arm64, no daemon there", env(func(e *kube.KusoEnvironment) { e.Spec.Placement = &kube.KusoPlacement{Nodes: []string{"arm"}} }), both[:1], "", "web runs on arm64 nodes, and no arm64 node runs a build daemon"},
	} {
		s, cs, _ := reuseTestService(t, "kuso")
		s.Namespace = "kuso"
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVREnvironments: "KusoEnvironmentList"})
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(c.env)
		if err != nil {
			t.Fatal(err)
		}
		if err := dyn.Tracker().Create(kube.GVREnvironments, &unstructured.Unstructured{Object: m}, "kuso"); err != nil {
			t.Fatal(err)
		}
		s.Kube.Dynamic = dyn
		for _, n := range []*corev1.Node{cp, node("amd", "amd64"), node("arm", "arm64")} {
			if _, err := cs.CoreV1().Nodes().Create(ctx, n, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range c.daemons {
			if _, err := cs.CoreV1().Pods("kuso").Create(ctx, d, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		b := &kube.KusoBuild{ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso"}, Spec: kube.KusoBuildSpec{Project: "shop", Service: "shop-web", Branch: "main"}}
		_, got, _, err := s.buildkitHost(ctx, b)
		var nb *noBuilderError
		if got != c.want || errors.As(err, &nb) != (c.err != "") || err != nil && !strings.Contains(err.Error(), c.err) {
			t.Errorf("%s: daemon on %q, err %v; want %q, %q", c.name, got, err, c.want, c.err)
		}
	}
}
