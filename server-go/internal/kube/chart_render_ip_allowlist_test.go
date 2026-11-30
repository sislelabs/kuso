package kube

import (
	"os/exec"
	"strings"
	"testing"
)

// The allowlist sits on every Ingress of the env, ahead of the password,
// and leaves the pods alone.
func TestKusoEnvironmentChart_IPAllowList(t *testing.T) {
	t.Parallel()
	base := []string{"ingressLimitsEnabled=true", "wildcardDomains[0].host=*.example.com", "wildcardDomains[0].tlsSecret=wc",
		"additionalHosts[0]=api.example.com", "domainRoutes[0].host=api.example.com", "domainRoutes[0].path=/v1", "basicAuthMarker=ab12"}
	off := renderEnvWithIngress(t, base...)
	list := append(base, "ipAllowList.ranges[0]=203.0.113.0/24", "ipAllowList.ranges[1]=2001:db8::/32")
	on := renderEnvWithIngress(t, list...)

	mw := docsOfKind(on, "Middleware")
	if !strings.Contains(mw, "ipAllowList:") || !strings.Contains(mw, `- "203.0.113.0/24"`) || !strings.Contains(mw, `- "2001:db8::/32"`) || strings.Contains(mw, "ipStrategy") {
		t.Errorf("middleware:\n%s", mw)
	}
	if !strings.Contains(mw, `X-Kuso-Access-ab12: "1"`) {
		t.Errorf("requests that passed are not marked:\n%s", mw)
	}
	const ref, mark = "kuso-alpha-web-production-allow@kubernetescrd", "kuso-alpha-web-production-allow-mark@kubernetescrd"
	ings := docsOfKind(on, "Ingress")
	if n := strings.Count(ings, "kind: Ingress"); n != 3 || strings.Count(ings, ref+","+mark) != n {
		t.Errorf("allowlist on %d of %d Ingresses:\n%s", strings.Count(ings, ref), n, ings)
	}
	for _, kind := range []string{"Deployment", "Service", "PodDisruptionBudget"} {
		if docsOfKind(off, kind) != docsOfKind(on, kind) {
			t.Errorf("the allowlist changed the %s", kind)
		}
	}
	if strings.Contains(off, "allow@kubernetescrd") {
		t.Error("rendered without a list")
	}

	// With a password the basicAuth middleware sets the mark, after the list.
	both := renderEnvWithIngress(t, append(list, "basicAuthSecret=s", "ipAllowList.behindProxy=true")...)
	if strings.Contains(both, "allow-mark") || !strings.Contains(docsOfKind(both, "Ingress"), ref+",kuso-alpha-web-production-auth@kubernetescrd") {
		t.Errorf("with a password:\n%s", docsOfKind(both, "Ingress"))
	}
	if !strings.Contains(docsOfKind(both, "Middleware"), "depth: 1") {
		t.Error("behindProxy doesn't read X-Forwarded-For")
	}

	// Never published open: a render that can't enforce the list fails.
	for _, sets := range [][]string{
		{"ipAllowList.ranges[0]=203.0.113.0/24"},
		{"ingressLimitsEnabled=true", "ipAllowList.ranges[0]=not-a-range"},
	} {
		args := []string{"template", "alpha-web-production", chartDir(t), "-n", "kuso", "--set", "project=alpha", "--set", "service=web",
			"--set", "image.repository=r", "--set", "image.tag=t", "--set", "host=web.example.com", "--api-versions", "traefik.io/v1alpha1/Middleware"}
		for _, s := range sets {
			args = append(args, "--set", s)
		}
		if out, err := exec.Command("helm", args...).CombinedOutput(); err == nil || !strings.Contains(string(out), "ipAllowList") {
			t.Errorf("%v rendered: %v", sets, err)
		}
	}
}
