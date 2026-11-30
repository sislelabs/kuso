package kube

import (
	"os/exec"
	"strings"
	"testing"
)

// docsOfKind returns the rendered manifests of one kind.
func docsOfKind(out, kind string) string {
	var got []string
	for _, d := range strings.Split(out, "\n---") {
		if strings.Contains(d, "\nkind: "+kind+"\n") {
			got = append(got, d)
		}
	}
	return strings.Join(got, "\n---")
}

// Maintenance reroutes the Ingress (wildcard included) and must not touch
// anything else: any other difference would restart pods.
func TestKusoEnvironmentChart_MaintenanceOnlyReroutesIngress(t *testing.T) {
	t.Parallel()
	base := []string{"wildcardDomains[0].host=*.example.com", "wildcardDomains[0].tlsSecret=wc", "replicaCount=2"}
	off := renderEnvWithIngress(t, base...)
	on := renderEnvWithIngress(t, append(base, "maintenance.enabled=true", "maintenance.message=hi")...)

	if n := strings.Count(docsOfKind(on, "Ingress"), "name: kuso-activator"); n != 2 {
		t.Errorf("maintenance routes %d of 2 hosts to the activator", n)
	}
	if strings.Contains(off, "kuso-activator") {
		t.Error("activator routed without maintenance")
	}
	for _, kind := range []string{"Deployment", "Service", "PodDisruptionBudget", "HorizontalPodAutoscaler"} {
		if docsOfKind(off, kind) != docsOfKind(on, kind) {
			t.Errorf("maintenance changed the %s", kind)
		}
	}
	if again := renderEnvWithIngress(t, append(base, "maintenance.enabled=false", "maintenance.message=hi")...); again != off {
		t.Error("maintenance.enabled=false renders differently from no maintenance")
	}
}

// Password protection adds the middleware to both Ingresses and leaves the
// pods alone; the marker header appears only when the env has one.
func TestKusoEnvironmentChart_BasicAuthMarker(t *testing.T) {
	t.Parallel()
	base := []string{"ingressLimitsEnabled=true", "wildcardDomains[0].host=*.example.com", "wildcardDomains[0].tlsSecret=wc"}
	off := renderEnvWithIngress(t, base...)
	auth := append(base, "basicAuthSecret=alpha-web-production-ingress-auth")
	on := renderEnvWithIngress(t, append(auth, "basicAuthMarker=ab12")...)

	if !strings.Contains(on, `headerField: "X-Kuso-Access-ab12"`) || !strings.Contains(on, `secret: "alpha-web-production-ingress-auth"`) {
		t.Errorf("middleware not rendered:\n%s", docsOfKind(on, "Middleware"))
	}
	if n := strings.Count(docsOfKind(on, "Ingress"), "kuso-alpha-web-production-auth@kubernetescrd"); n != 2 {
		t.Errorf("auth middleware on %d of 2 Ingresses", n)
	}
	if docsOfKind(off, "Deployment") != docsOfKind(on, "Deployment") {
		t.Error("password protection changed the Deployment")
	}
	if strings.Contains(renderEnvWithIngress(t, auth...), "headerField") {
		t.Error("headerField rendered without a marker")
	}
}

// Without Traefik middlewares the release must fail rather than publish a
// protected env.
func TestKusoEnvironmentChart_BasicAuthFailsClosed(t *testing.T) {
	t.Parallel()
	helmBin, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH; skipping chart render test")
	}
	out, err := exec.Command(helmBin, "template", "e", chartDir(t), "-n", "kuso", "--set", "host=web.example.com",
		"--set", "basicAuthSecret=s", "--set", "basicAuthMarker=ab").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "basicAuthSecret needs Traefik Middlewares") {
		t.Fatalf("err=%v\n%s", err, out)
	}
}
