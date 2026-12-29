package envisolation

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

type fakeSettings struct {
	v   string
	err error
}

func (f fakeSettings) GetSetting(context.Context, string) (string, error) { return f.v, f.err }

func TestNodeIPBlock_SettingBeatsEnv(t *testing.T) {
	for _, c := range []struct {
		setting, env string
		on           bool
		source       string
	}{
		{"", "", false, "default"},
		{"", "on", true, "env"},
		{"off", "on", false, "setting"},
		{"on", "", true, "setting"},
		{"on", "off", true, "setting"},
	} {
		t.Setenv("KUSO_BLOCK_NODE_IPS", c.env)
		on, source, err := NodeIPBlock(context.Background(), fakeSettings{v: c.setting})
		if err != nil || on != c.on || source != c.source {
			t.Errorf("setting=%q env=%q: got %v/%s/%v, want %v/%s", c.setting, c.env, on, source, err, c.on, c.source)
		}
	}
}

func TestIngressHairpinSafe(t *testing.T) {
	t.Parallel()
	lb := func(name string, typ corev1.ServiceType, ips ...string) corev1.Service {
		s := corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.ServiceSpec{Type: typ}}
		for _, ip := range ips {
			s.Status.LoadBalancer.Ingress = append(s.Status.LoadBalancer.Ingress, corev1.LoadBalancerIngress{IP: ip})
		}
		return s
	}
	cidrs := []string{"5.75.1.2/32"}
	for name, c := range map[string]struct {
		svcs  []corev1.Service
		cidrs []string
		want  bool
	}{
		"servicelb":           {[]corev1.Service{lb("traefik", corev1.ServiceTypeLoadBalancer, "5.75.1.2")}, cidrs, true},
		"cloud lb":            {[]corev1.Service{lb("traefik", corev1.ServiceTypeLoadBalancer, "9.9.9.9")}, cidrs, false},
		"host network":        {[]corev1.Service{lb("traefik", corev1.ServiceTypeClusterIP)}, cidrs, false},
		"no ingress at all":   {nil, cidrs, false},
		"no public node IPs":  {nil, nil, true},
		"other load balancer": {[]corev1.Service{lb("postgres", corev1.ServiceTypeLoadBalancer, "5.75.1.2")}, cidrs, false},
	} {
		if got := IngressHairpinSafe(c.svcs, c.cidrs); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

func buildkitPolicy(except ...string) *networkingv1.NetworkPolicy {
	return &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: buildkitEgressPolicy, Namespace: "kuso"},
		Spec: networkingv1.NetworkPolicySpec{Egress: []networkingv1.NetworkPolicyEgressRule{
			{To: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{}}}},
			{To: []networkingv1.NetworkPolicyPeer{{IPBlock: &networkingv1.IPBlock{CIDR: "0.0.0.0/0", Except: except}}}},
		}},
	}
}

// Dockerfile RUN steps run in buildkitd's network namespace, so the project
// policies don't cover them.
func TestSyncAll_BuildkitEgressFollowsNodeBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const admins = "203.0.113.9/32"
	cs := fake.NewSimpleClientset(
		node("n1", corev1.NodeAddress{Type: corev1.NodeInternalIP, Address: "5.75.1.2"}),
		buildkitPolicy("10.0.0.0/8", admins))
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
	})
	run := func(st SettingReader) {
		(&Syncer{Kube: &kube.Client{Clientset: cs, Dynamic: dyn}, HomeNS: "kuso", Settings: st,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}).SyncAll(ctx)
	}
	want := func(step string, except ...string) {
		t.Helper()
		np, err := cs.NetworkingV1().NetworkPolicies("kuso").Get(ctx, buildkitEgressPolicy, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := np.Spec.Egress[1].To[0].IPBlock.Except; !slices.Equal(got, except) {
			t.Errorf("%s: except = %v, want %v", step, got, except)
		}
	}
	run(fakeSettings{v: "off"})
	want("off", "10.0.0.0/8", admins)
	run(fakeSettings{v: "on"})
	want("on", "10.0.0.0/8", admins, "5.75.1.2/32")
	run(fakeSettings{err: errors.New("db down")})
	want("unreadable setting keeps it", "10.0.0.0/8", admins, "5.75.1.2/32")

	// kuso upgrade re-applies the shipped policy; the annotation survives.
	np, _ := cs.NetworkingV1().NetworkPolicies("kuso").Get(ctx, buildkitEgressPolicy, metav1.GetOptions{})
	np.Spec = buildkitPolicy("10.0.0.0/8", admins).Spec
	if _, err := cs.NetworkingV1().NetworkPolicies("kuso").Update(ctx, np, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	run(fakeSettings{v: "on"})
	want("after re-apply", "10.0.0.0/8", admins, "5.75.1.2/32")

	before := len(cs.Actions())
	run(fakeSettings{v: "on"})
	for _, a := range cs.Actions()[before:] {
		if a.GetVerb() == "update" {
			t.Fatalf("steady state wrote %v", a)
		}
	}
	run(fakeSettings{v: "off"})
	want("off again", "10.0.0.0/8", admins)
}

// ISO-02: the chart names addon pods by release to tell a preview's
// database from production's.
func TestSyncAll_WritesAddonScopes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	on := true
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVREnvironments: "KusoEnvironmentList", kube.GVRAddons: "KusoAddonList",
	})
	add := func(gvr schema.GroupVersionResource, kind string, v any) {
		_, u := obj(t, gvr, kind, v)
		if err := dyn.Tracker().Create(gvr, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	for name, np := range map[string]*kube.KusoProjectNetworkPolicy{"p": {EnvIsolation: &on}, "flat": nil} {
		add(kube.GVRProjects, "KusoProject", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Spec: kube.KusoProjectSpec{NetworkPolicy: np}})
	}
	addon := func(project, name, specScope, label string) {
		a := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
			Spec: kube.KusoAddonSpec{Project: project, Kind: "postgres", EnvScope: specScope}}
		if label != "" {
			a.Labels = map[string]string{kube.LabelEnv: label}
		}
		add(kube.GVRAddons, "KusoAddon", a)
	}
	addon("p", "p-db", "", "")
	addon("p", "p-db-pr-7", "preview-pr-7", "preview-pr-7")
	addon("p", "p-db-staging", "", "staging") // clone from before spec.envScope
	addon("flat", "flat-db", "", "")
	s := &Syncer{Kube: &kube.Client{Clientset: fake.NewSimpleClientset(), Dynamic: dyn}, HomeNS: "kuso",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	s.SyncAll(ctx)
	p, err := s.Kube.GetKusoProject(ctx, "kuso", "p")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"p-db": "production", "p-db-pr-7": "preview-pr-7", "p-db-staging": "staging"}
	if !maps.Equal(p.Spec.NetworkPolicy.AddonScopes, want) {
		t.Fatalf("addonScopes = %v", p.Spec.NetworkPolicy.AddonScopes)
	}
	if f, _ := s.Kube.GetKusoProject(ctx, "kuso", "flat"); f.Spec.NetworkPolicy != nil {
		t.Fatalf("project without env isolation was written: %+v", f.Spec.NetworkPolicy)
	}
	before := len(dyn.Actions())
	s.SyncAll(ctx)
	for _, a := range dyn.Actions()[before:] {
		if a.GetVerb() == "update" {
			t.Fatalf("second pass wrote %v", a)
		}
	}
}
