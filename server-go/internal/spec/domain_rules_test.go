package spec

import (
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// Domain rules survive live → export → YAML → parse with no planned
// change, and a change to any of them is planned.
func TestDomainRulesRoundTrip(t *testing.T) {
	t.Parallel()
	live := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "shop-api"},
		Spec: kube.KusoServiceSpec{Project: "shop", Domains: []kube.KusoDomain{
			{Host: "shop.io", TLS: true, KusoDomainRules: kube.KusoDomainRules{Path: "/api", StripPath: true, Headers: map[string]string{"X-Frame-Options": "DENY"}}},
			{Host: "www.shop.io", TLS: true, KusoDomainRules: kube.KusoDomainRules{RedirectTo: "shop.io"}},
		}},
	}
	raw, err := yaml.Marshal(File{Project: "shop", Services: []ServiceSpec{exportService("shop", *live)}})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(raw)
	if err != nil {
		t.Fatalf("parse:\n%s\n%v", raw, err)
	}
	got := f.Services[0]
	if len(got.Domains) != 2 || got.Domains[0].Path != "/api" || !got.Domains[0].StripPath ||
		got.Domains[0].Headers["X-Frame-Options"] != "DENY" || got.Domains[1].RedirectTo != "shop.io" {
		t.Fatalf("parsed domains = %+v from\n%s", got.Domains, raw)
	}
	if !strings.Contains(string(raw), "path: /api") {
		t.Errorf("rules are not inline in the YAML:\n%s", raw)
	}
	got.Domains[0].Path = "/api/"
	if req, fields := diffServiceSpec(live, got); req.Domains != nil || len(fields) != 0 {
		t.Errorf("unchanged rules planned a change: %+v", fields)
	}
	for name, edit := range map[string]func(*DomainSpec){
		"path":    func(d *DomainSpec) { d.Path = "/v2" },
		"strip":   func(d *DomainSpec) { d.StripPath = false },
		"headers": func(d *DomainSpec) { d.Headers = map[string]string{"X-Frame-Options": "SAMEORIGIN"} },
		"clear":   func(d *DomainSpec) { d.KusoDomainRules = kube.KusoDomainRules{} },
	} {
		want := exportService("shop", *live)
		edit(&want.Domains[0])
		req, _ := diffServiceSpec(live, want)
		if req.Domains == nil || !reflect.DeepEqual((*req.Domains)[0].KusoDomainRules, want.Domains[0].KusoDomainRules) {
			t.Errorf("%s: change not sent: %+v", name, req.Domains)
		}
	}
	if c := serviceCreateReq(got); len(c.Domains) != 2 || c.Domains[1].RedirectTo != "shop.io" {
		t.Errorf("create request domains = %+v", c.Domains)
	}
}
