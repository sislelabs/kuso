package hostroute

import (
	"testing"

	"kuso/server/internal/kube"
)

func env(host string, extra []string, routes ...kube.KusoDomainRoute) *kube.KusoEnvironment {
	e := &kube.KusoEnvironment{}
	e.Spec.Host, e.Spec.AdditionalHosts, e.Spec.DomainRoutes = host, extra, routes
	return e
}

func route(host, path string, strip bool) kube.KusoDomainRoute {
	return kube.KusoDomainRoute{Host: host, KusoDomainRules: kube.KusoDomainRules{Path: path, StripPath: strip}}
}

func TestLookup(t *testing.T) {
	t.Parallel()
	x := New[string]()
	x.AddEnv(env("web.x.io", []string{"Shop.io"}), "web")
	x.AddEnv(env("api.x.io", []string{"shop.io", "only.io"}, route("shop.io", "/api", true), route("only.io", "/api", false), route("stale.io", "/z", false)), "api")
	x.AddEnv(env("v2.x.io", []string{"shop.io"}, route("SHOP.io", "/api/v2", false)), "v2")
	wild := env("", nil)
	wild.Spec.WildcardDomains = []kube.KusoWildcardDomain{{Host: "*.io"}}
	x.AddEnv(wild, "wild")

	for _, c := range []struct{ host, path, want, strip string }{
		{"shop.io", "/", "web", ""},
		{"SHOP.IO", "", "web", ""},
		{"shop.io", "/api", "api", "/api"},
		{"shop.io", "/api/", "api", "/api"},
		{"shop.io", "/api/users", "api", "/api"},
		{"shop.io", "/apiary", "web", ""},
		{"shop.io", "/api/v2/x", "v2", ""},
		{"shop.io", "/api/../admin", "web", ""},
		{"api.x.io", "/anything", "api", ""},
		// A path-limited host leaves the rest to a wildcard covering it.
		{"only.io", "/", "wild", ""},
		{"only.io", "/api/x", "api", ""},
		// A rule for a host the env doesn't serve claims nothing.
		{"stale.io", "/z", "wild", ""},
		{"a.b.io", "/", "", ""},
	} {
		m, ok := x.Lookup(c.host, c.path)
		if m.Target != c.want || m.Strip != c.strip || ok != (c.want != "") {
			t.Errorf("%s%s = %q strip %q (%v), want %q strip %q", c.host, c.path, m.Target, m.Strip, ok, c.want, c.strip)
		}
	}
}
