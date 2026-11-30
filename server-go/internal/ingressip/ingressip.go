// Package ingressip says whether the cluster's Traefik sees the real client
// address, which an IP allowlist is worthless without: behind a
// source-NATing Service every request comes from a node, and behind a
// trusted proxy the address is a header anyone in the trusted range can set.
package ingressip

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
	"kuso/server/internal/reqlog"
)

// Report says which allowlist modes can be trusted, with the reason when one
// can't.
type Report struct {
	// Direct: the connection's own address is the client.
	Direct       bool
	DirectReason string
	// Proxy: the last X-Forwarded-For entry is the client, put there by a
	// proxy only Traefik's trusted ranges contain.
	Proxy       bool
	ProxyReason string
}

const etpHelp = "set externalTrafficPolicy: Local on it (helm upgrade traefik … --reuse-values --set service.spec.externalTrafficPolicy=Local; every node that takes traffic then needs a Traefik pod)"

// Detect reads Traefik's pods and Services. Anything it can't see counts
// against trust.
func Detect(ctx context.Context, kc *kube.Client) (Report, error) {
	pods, err := reqlog.Pods(ctx, kc)
	if err != nil {
		return Report{}, err
	}
	if len(pods) == 0 {
		return refuse("no Traefik pods were found, so kuso can't tell whether client addresses are real"), nil
	}
	svcs, err := kc.Clientset.CoreV1().Services(pods[0].Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return Report{}, fmt.Errorf("list traefik services: %w", err)
	}
	return judge(pods, svcs.Items), nil
}

func refuse(why string) Report { return Report{DirectReason: why, ProxyReason: why} }

func judge(pods []corev1.Pod, svcs []corev1.Service) Report {
	exposed := false
	for i := range svcs {
		s := &svcs[i]
		if s.Spec.Type != corev1.ServiceTypeLoadBalancer && s.Spec.Type != corev1.ServiceTypeNodePort && len(s.Spec.ExternalIPs) == 0 {
			continue
		}
		if len(s.Spec.Selector) == 0 || !slices.ContainsFunc(pods, func(p corev1.Pod) bool {
			return labels.SelectorFromSet(s.Spec.Selector).Matches(labels.Set(p.Labels))
		}) {
			continue
		}
		exposed = true
		if s.Spec.ExternalTrafficPolicy != corev1.ServiceExternalTrafficPolicyLocal {
			return refuse(fmt.Sprintf("the Traefik Service %s/%s replaces client addresses with a node's; %s", s.Namespace, s.Name, etpHelp))
		}
	}
	if !exposed && !slices.ContainsFunc(pods, onHost) {
		return refuse("Traefik is not exposed by a Service or on the host, so requests reach it through something in the cluster (a tunnel) and their client addresses can't be checked")
	}

	var web, websecure entrypoint
	for i := range pods {
		c := readConfig(&pods[i])
		if c.hidden {
			return refuse("Traefik is configured from a file, so kuso can't see which proxies it trusts")
		}
		for _, e := range []entrypoint{c.web, c.websecure} {
			if e.proxyInsecure || trustsAny(e.proxyTrusted, pods) {
				return refuse("Traefik accepts the PROXY protocol from anyone, or from the pod network, so a client address can be forged; limit proxyProtocol.trustedIPs to the load balancer")
			}
		}
		if i == 0 {
			web, websecure = c.web, c.websecure
		} else if !web.same(c.web) || !websecure.same(c.websecure) {
			return refuse("Traefik pods run with different settings (a rollout?); try again when it is done")
		}
	}

	out := Report{Direct: true}
	for _, e := range []entrypoint{web, websecure} {
		switch {
		case e.forwardInsecure:
			out.ProxyReason = "Traefik trusts forwarded headers from everyone (forwardedHeaders.insecure), so X-Forwarded-For can be forged"
		case len(e.forwardTrusted) == 0:
			out.ProxyReason = "Traefik trusts no proxy: set forwardedHeaders.trustedIPs on the web and websecure entrypoints to your proxy's ranges"
		case trustsAny(e.forwardTrusted, pods):
			out.ProxyReason = "Traefik trusts forwarded headers from the pod network, so any pod can forge X-Forwarded-For"
		}
	}
	out.Proxy = out.ProxyReason == ""
	return out
}

func onHost(p corev1.Pod) bool {
	if p.Spec.HostNetwork {
		return true
	}
	for _, c := range p.Spec.Containers {
		for _, port := range c.Ports {
			if port.HostPort != 0 {
				return true
			}
		}
	}
	return false
}

type entrypoint struct {
	forwardTrusted, proxyTrusted   []string
	forwardInsecure, proxyInsecure bool
}

func (e entrypoint) same(o entrypoint) bool {
	return slices.Equal(e.forwardTrusted, o.forwardTrusted) && slices.Equal(e.proxyTrusted, o.proxyTrusted) &&
		e.forwardInsecure == o.forwardInsecure && e.proxyInsecure == o.proxyInsecure
}

type config struct {
	web, websecure entrypoint
	hidden         bool
}

// readConfig reads the static configuration from the container's arguments
// and environment, the two places the chart puts it.
func readConfig(p *corev1.Pod) config {
	var c config
	for i := range p.Spec.Containers {
		ct := &p.Spec.Containers[i]
		for _, a := range append(slices.Clone(ct.Command), ct.Args...) {
			k, v, _ := strings.Cut(strings.TrimLeft(a, "-"), "=")
			c.set(strings.ToLower(k), v)
		}
		for _, e := range ct.Env {
			if k, ok := strings.CutPrefix(e.Name, "TRAEFIK_"); ok {
				c.set(strings.ToLower(strings.ReplaceAll(k, "_", ".")), e.Value)
			}
		}
		for _, f := range ct.EnvFrom {
			c.hidden = c.hidden || f.ConfigMapRef != nil || f.SecretRef != nil
		}
	}
	return c
}

func (c *config) set(key, value string) {
	if key == "configfile" {
		c.hidden = true
		return
	}
	rest, ok := strings.CutPrefix(key, "entrypoints.")
	if !ok {
		return
	}
	name, option, _ := strings.Cut(rest, ".")
	var e *entrypoint
	switch name {
	case "web":
		e = &c.web
	case "websecure":
		e = &c.websecure
	default:
		return
	}
	on := value == "" || strings.EqualFold(value, "true")
	switch option {
	case "forwardedheaders.trustedips":
		e.forwardTrusted = splitList(value)
	case "forwardedheaders.insecure":
		e.forwardInsecure = on
	case "proxyprotocol.trustedips":
		e.proxyTrusted = splitList(value)
	case "proxyprotocol.insecure":
		e.proxyInsecure = on
	}
}

func splitList(v string) []string {
	var out []string
	for _, s := range strings.Split(v, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// trustsAny reports whether a range can't be read, is everything, or holds
// one of Traefik's own pod addresses (the pod network, where any tenant can
// connect from).
func trustsAny(ranges []string, pods []corev1.Pod) bool {
	for _, r := range ranges {
		p, err := netip.ParsePrefix(r)
		if err != nil {
			a, err := netip.ParseAddr(r)
			if err != nil {
				return true
			}
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Bits() == 0 {
			return true
		}
		for i := range pods {
			if pods[i].Spec.HostNetwork {
				continue
			}
			if a, err := netip.ParseAddr(pods[i].Status.PodIP); err == nil && p.Contains(a) {
				return true
			}
		}
	}
	return false
}

// ParseRanges validates and normalises an allowlist: addresses become /32 or
// /128, host bits are cleared, duplicates go.
func ParseRanges(in []string, max int) ([]string, error) {
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			a, aerr := netip.ParseAddr(s)
			if aerr != nil || a.Zone() != "" {
				return nil, fmt.Errorf("%q is not an IP address or CIDR range", s)
			}
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		}
		if p.Addr().Is4In6() {
			return nil, fmt.Errorf("%q: write IPv4 ranges in IPv4 form", s)
		}
		if p.Bits() == 0 {
			return nil, fmt.Errorf("%q allows every address", s)
		}
		if r := p.Masked().String(); !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("name at least one address or range")
	}
	if len(out) > max {
		return nil, fmt.Errorf("at most %d ranges", max)
	}
	slices.Sort(out)
	return out, nil
}
