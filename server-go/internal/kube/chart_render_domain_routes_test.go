package kube

import (
	"encoding/json"
	"strings"
	"testing"
)

func renderRoutes(t *testing.T, routes []KusoDomainRoute, more ...string) string {
	t.Helper()
	b, err := json.Marshal(routes)
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"ingressLimitsEnabled=true", "ingressClassName=traefik", "tlsEnabled=true", "clusterIssuer=le", "additionalHosts={shop.io,www.shop.io}"}
	return renderEnvWithIngress(t, append(append(base, more...), jsonSet+"domainRoutes="+string(b))...)
}

func ingressOf(t *testing.T, out, host string) string {
	t.Helper()
	for _, d := range strings.Split(docsOfKind(out, "Ingress"), "\n---") {
		if strings.Contains(d, `- host: "`+host+`"`) {
			return d
		}
	}
	t.Fatalf("no Ingress routes %s:\n%s", host, docsOfKind(out, "Ingress"))
	return ""
}

func r(host string, rules KusoDomainRules) KusoDomainRoute {
	return KusoDomainRoute{Host: host, KusoDomainRules: rules}
}

// An env without rules, or with rules only for hosts it doesn't serve,
// renders exactly as before.
func TestKusoEnvironmentChart_DomainRoutesUnusedIsIdentical(t *testing.T) {
	t.Parallel()
	off := renderEnvWithIngress(t, "ingressLimitsEnabled=true", "ingressClassName=traefik", "tlsEnabled=true", "clusterIssuer=le", "additionalHosts={shop.io,www.shop.io}")
	if renderRoutes(t, []KusoDomainRoute{}) != off || renderRoutes(t, []KusoDomainRoute{r("gone.io", KusoDomainRules{Path: "/x"})}) != off {
		t.Error("an unused domainRoutes changed the render")
	}
}

func TestKusoEnvironmentChart_DomainRoutes(t *testing.T) {
	t.Parallel()
	out := renderRoutes(t, []KusoDomainRoute{
		r("shop.io", KusoDomainRules{Path: "/api", StripPath: true, Headers: map[string]string{"X-Frame-Options": "DENY"}}),
		r("www.shop.io", KusoDomainRules{RedirectTo: "shop.io"}),
	}, "basicAuthSecret=s", "basicAuthMarker=ab", "requestLimits.maxConcurrent=5", "requestLimits.ratePerSecond=3")

	main := ingressOf(t, out, "web.example.com")
	if strings.Contains(main, `- host: "shop.io"`) || strings.Contains(main, `- host: "www.shop.io"`) {
		t.Errorf("a host with rules is still routed plainly:\n%s", main)
	}
	// cert-manager keeps issuing for every host through the main Ingress.
	for _, sec := range []string{"tls-extra-shop-io", "tls-extra-www-shop-io"} {
		if !strings.Contains(main, sec) {
			t.Errorf("main Ingress lost TLS entry %s", sec)
		}
	}
	api, www := ingressOf(t, out, "shop.io"), ingressOf(t, out, "www.shop.io")
	for name, d := range map[string]string{"api": api, "www": www} {
		for _, mw := range []string{"-redirect@", "-auth@", "-inflight@", "-ratelimit@"} {
			if !strings.Contains(d, mw) {
				t.Errorf("%s route is missing middleware %s:\n%s", name, mw, d)
			}
		}
		if strings.Contains(d, "cluster-issuer") {
			t.Errorf("%s route asks cert-manager for a second certificate", name)
		}
	}
	for _, want := range []string{"path: \"/api\"\n            pathType: Exact", "path: \"/api/\"\n            pathType: Prefix", `router.priority: "10004"`, "-strip@", "-headers@", "tls-extra-shop-io"} {
		if !strings.Contains(api, want) {
			t.Errorf("api route lacks %q:\n%s", want, api)
		}
	}
	if strings.Contains(api, "path: /\n") {
		t.Error("a path route also serves the whole host")
	}
	if !strings.Contains(www, "-to@") || strings.Contains(www, "router.priority") || strings.Contains(www, "-strip@") {
		t.Errorf("redirect route:\n%s", www)
	}
	mws := docsOfKind(out, "Middleware")
	for _, want := range []string{`replacement: "${1}://shop.io${2}"`, `- "/api"`, `"X-Frame-Options": "DENY"`} {
		if !strings.Contains(mws, want) {
			t.Errorf("middlewares lack %q:\n%s", want, mws)
		}
	}
	off := renderEnvWithIngress(t)
	if docsOfKind(off, "Deployment") != docsOfKind(renderEnvWithIngress(t, jsonSet+`domainRoutes=[{"host":"web.example.com","redirectTo":"a.io"}]`), "Deployment") {
		t.Error("rules changed the Deployment")
	}
}

// Asleep, stopped or in maintenance: the route goes to the activator, which
// resolves by the full path and strips it itself.
func TestKusoEnvironmentChart_DomainRoutesThroughActivator(t *testing.T) {
	t.Parallel()
	routes := []KusoDomainRoute{r("shop.io", KusoDomainRules{Path: "/api", StripPath: true, Headers: map[string]string{"X-A": "b"}})}
	for _, set := range []string{"maintenance.enabled=true", "stopped=true", "sleep.enabled=true", "autoSleep=true"} {
		out := renderRoutes(t, routes, set)
		d := ingressOf(t, out, "shop.io")
		if strings.Count(d, "name: kuso-activator") != 2 || strings.Contains(d, "-strip@") || strings.Contains(out, "stripPrefix") {
			t.Errorf("%s: route must reach the activator unstripped:\n%s", set, d)
		}
		if !strings.Contains(d, "-headers@") {
			t.Errorf("%s: route lost its headers", set)
		}
	}
}

// The server validates every field; a CR written around it must still not
// put anything else into a Traefik rule or Middleware.
func TestKusoEnvironmentChart_DomainRoutesInjection(t *testing.T) {
	t.Parallel()
	out := renderRoutes(t, []KusoDomainRoute{
		r("shop.io", KusoDomainRules{Path: "/a`) || Host(`victim.io"}),
		r("www.shop.io", KusoDomainRules{RedirectTo: "x.io/${1}", Headers: map[string]string{"X-A": "a\nb", "B\nC": "d", "X-Ok": "{{ .Values.host }}"}}),
	})
	if strings.Contains(out, "victim.io") || strings.Contains(out, `host: "shop.io"`) {
		t.Errorf("an unusable path was rendered or widened to the whole host:\n%s", docsOfKind(out, "Ingress"))
	}
	mws := docsOfKind(out, "Middleware")
	if strings.Contains(mws, "redirectRegex") || strings.Contains(mws, "X-A") || strings.Contains(mws, "B\\nC") {
		t.Errorf("unsafe values rendered:\n%s", mws)
	}
	if !strings.Contains(mws, `"X-Ok": "{{ .Values.host }}"`) {
		t.Errorf("a safe header value must be kept literally:\n%s", mws)
	}
}

// When every host has rules there is no main Ingress, so the route itself
// must ask cert-manager for the certificate.
func TestKusoEnvironmentChart_DomainRoutesOnly(t *testing.T) {
	t.Parallel()
	out := renderEnvWithIngress(t, "ingressLimitsEnabled=true", "ingressClassName=traefik", "tlsEnabled=true", "clusterIssuer=le",
		jsonSet+`domainRoutes=[{"host":"web.example.com","headers":{"X-A":"b"}}]`)
	d := ingressOf(t, out, "web.example.com")
	if !strings.Contains(d, `cert-manager.io/cluster-issuer: "le"`) || !strings.Contains(d, `secretName: "alpha-web-production-tls"`) {
		t.Errorf("route:\n%s", d)
	}
	if n := strings.Count(docsOfKind(out, "Ingress"), "kind: Ingress"); n != 1 {
		t.Errorf("%d Ingresses, want 1", n)
	}
}
