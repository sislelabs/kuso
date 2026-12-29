package ingressip

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func traefik(args ...string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik-1", Namespace: "traefik", Labels: map[string]string{"app.kubernetes.io/name": "traefik"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Args: args}}},
		Status:     corev1.PodStatus{PodIP: "10.42.0.9"},
	}
}

func svc(typ corev1.ServiceType, etp corev1.ServiceExternalTrafficPolicy) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: "traefik", Namespace: "traefik"},
		Spec:       corev1.ServiceSpec{Type: typ, ExternalTrafficPolicy: etp, Selector: map[string]string{"app.kubernetes.io/name": "traefik"}},
	}
}

const (
	lb      = corev1.ServiceTypeLoadBalancer
	local   = corev1.ServiceExternalTrafficPolicyLocal
	cluster = corev1.ServiceExternalTrafficPolicyCluster
)

func TestDetect(t *testing.T) {
	t.Parallel()
	cf := []string{
		"--entryPoints.web.forwardedHeaders.trustedIPs=173.245.48.0/20,2400:cb00::/32",
		"--entrypoints.websecure.forwardedheaders.trustedips=173.245.48.0/20,2400:cb00::/32",
	}
	hostNet := traefik()
	hostNet.Spec.HostNetwork = true
	fromEnv := traefik()
	fromEnv.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "TRAEFIK_ENTRYPOINTS_WEB_PROXYPROTOCOL_INSECURE", Value: "true"}}
	secondary := svc(corev1.ServiceTypeNodePort, cluster)
	secondary.Name = "traefik-nodeport"
	for _, c := range []struct {
		name          string
		pod           *corev1.Pod
		svcs          []*corev1.Service
		direct, proxy bool
		reason        string
	}{
		{"nothing running", nil, nil, false, false, "no Traefik pods"},
		{"default install", traefik(), []*corev1.Service{svc(lb, cluster)}, false, false, "externalTrafficPolicy: Local"},
		{"policy unset", traefik(), []*corev1.Service{svc(lb, "")}, false, false, "externalTrafficPolicy: Local"},
		{"local", traefik(), []*corev1.Service{svc(lb, local)}, true, false, "trusts no proxy"},
		{"local, but also a NodePort", traefik(), []*corev1.Service{svc(lb, local), secondary}, false, false, "traefik-nodeport"},
		{"host network", hostNet, []*corev1.Service{svc(corev1.ServiceTypeClusterIP, "")}, true, false, ""},
		{"tunnel", traefik(), []*corev1.Service{svc(corev1.ServiceTypeClusterIP, "")}, false, false, "tunnel"},
		{"cloudflare in front", traefik(cf...), []*corev1.Service{svc(lb, local)}, true, true, ""},
		{"cloudflare, source NAT", traefik(cf...), []*corev1.Service{svc(lb, cluster)}, false, false, "externalTrafficPolicy"},
		{"only one entrypoint trusts", traefik(cf[0]), []*corev1.Service{svc(lb, local)}, true, false, "trusts no proxy"},
		{"trusts the pod network", traefik("--entryPoints.web.forwardedHeaders.trustedIPs=10.0.0.0/8", "--entryPoints.websecure.forwardedHeaders.trustedIPs=10.0.0.0/8"), []*corev1.Service{svc(lb, local)}, true, false, "pod network"},
		{"trusts everyone", traefik(append(cf, "--entryPoints.web.forwardedHeaders.insecure")...), []*corev1.Service{svc(lb, local)}, true, false, "insecure"},
		{"proxy protocol from the balancer", traefik("--entryPoints.websecure.proxyProtocol.trustedIPs=192.168.5.1/32"), []*corev1.Service{svc(lb, local)}, true, false, ""},
		{"proxy protocol from everyone", traefik("--entryPoints.websecure.proxyProtocol.insecure=true"), []*corev1.Service{svc(lb, local)}, false, false, "PROXY protocol"},
		{"proxy protocol from everyone, by env", fromEnv, []*corev1.Service{svc(lb, local)}, false, false, "PROXY protocol"},
		{"proxy protocol from pods", traefik("--entryPoints.web.proxyProtocol.trustedIPs=10.42.0.0/16"), []*corev1.Service{svc(lb, local)}, false, false, "PROXY protocol"},
		{"config file", traefik("--configFile=/etc/traefik.yml"), []*corev1.Service{svc(lb, local)}, false, false, "from a file"},
	} {
		cs := k8sfake.NewSimpleClientset()
		if c.pod != nil {
			_ = cs.Tracker().Add(c.pod)
		}
		for _, s := range c.svcs {
			_ = cs.Tracker().Add(s)
		}
		r, err := Detect(t.Context(), &kube.Client{Clientset: cs})
		if err != nil {
			t.Fatal(err)
		}
		if r.Direct != c.direct || r.Proxy != c.proxy || (!r.Direct) != (r.DirectReason != "") || (!r.Proxy) != (r.ProxyReason != "") {
			t.Errorf("%s: %+v", c.name, r)
		}
		if !strings.Contains(r.DirectReason+r.ProxyReason, c.reason) {
			t.Errorf("%s: reason %q, want %q", c.name, r.DirectReason+r.ProxyReason, c.reason)
		}
	}
	a, b := traefik(), traefik(cf...)
	b.Name = "traefik-2"
	if r := judge([]corev1.Pod{*a, *b}, []corev1.Service{*svc(lb, local)}); r.Direct || r.Proxy {
		t.Errorf("pods that disagree: %+v", r)
	}
}

func TestParseRanges(t *testing.T) {
	t.Parallel()
	got, err := ParseRanges([]string{" 203.0.113.7 ", "198.51.100.9/24", "2001:db8::1", "198.51.100.0/24", "", "::ffff:192.0.2.1"}, 50)
	want := []string{"192.0.2.1/32", "198.51.100.0/24", "2001:db8::1/128", "203.0.113.7/32"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%v, %v", got, err)
	}
	for _, bad := range [][]string{nil, {""}, {"0.0.0.0/0"}, {"::/0"}, {"shop.com"}, {"1.2.3.4/33"}, {"fe80::1%eth0"}, {"::ffff:1.2.3.0/120"}, {"1.1.1.1", "1.1.1.2", "1.1.1.3"}, {"1.2.3.4\"\nx: y"}} {
		if got, err := ParseRanges(bad, 2); err == nil {
			t.Errorf("%q accepted as %v", bad, got)
		}
	}
}
