package spec

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// What export writes has to give the same service in another project.
func TestExport_KeepsWhatAnotherProjectNeeds(t *testing.T) {
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, `services:
  - {name: web, runtime: dockerfile, strictBuildSecrets: false, domains: [{host: web.example.com, tls: true}],
     env: {PUB: "${{ web.PUBLIC_URL }}", PUBH: "${{ web.PUBLIC_HOST }}", IN: "${{ web.URL }}"}}
`))
	f, err := Export(context.Background(), k, "kuso", "shop")
	if err != nil {
		t.Fatal(err)
	}
	web := f.Services[0]
	if web.StrictBuildSecrets == nil || *web.StrictBuildSecrets {
		t.Errorf("strictBuildSecrets = %v, want false", web.StrictBuildSecrets)
	}
	for name, want := range map[string]string{"PUB": "PUBLIC_URL", "PUBH": "PUBLIC_HOST", "IN": "URL"} {
		if got := web.Env[name].Value; got != "${{ web."+want+" }}" {
			t.Errorf("%s = %q, want the reference to web.%s", name, got, want)
		}
	}
	if d := planDiff(mustPlan(t, k, f)); d != "" {
		t.Errorf("the export plans a change: %s", d)
	}
}

// Two services on one host: the address names neither.
func TestServiceRefValues_SharedPublicHostStaysLiteral(t *testing.T) {
	t.Parallel()
	doms := []kube.KusoDomain{{Host: "example.com", TLS: true}}
	k, ns := fakeKube(t, seedProject("shop"))
	svcs := []kube.KusoService{
		{Spec: kube.KusoServiceSpec{Project: "shop", Domains: doms}},
		{Spec: kube.KusoServiceSpec{Project: "shop", Domains: doms}},
	}
	svcs[0].Name, svcs[1].Name = "shop-web", "shop-api"
	refs := serviceRefValues("shop", newEnvDiffer(context.Background(), k, ns, "shop", svcs).svcRefs, svcs)
	if got := refs["https://example.com"]; got != "" {
		t.Errorf("shared address maps to %q", got)
	}
}
