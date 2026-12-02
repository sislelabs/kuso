package kusoCli

import (
	"bytes"
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestRenderApplyResult_ShowsCostPerLineAndTotal(t *testing.T) {
	body := []byte(`{"servicesToUpdate":["web"],"addonsToCreate":["cache"],
		"cost":{"lines":[{"resource":"service:web","delta":"+€2.00/mo"},{"resource":"addon:cache","delta":"+€4.40/mo"}],
		"after":{"text":"€30.00/mo"},"delta":"+€6.40/mo","note":"Estimate."}}`)
	var out bytes.Buffer
	renderApplyResult(&out, &out, body, true)
	got := out.String()
	for _, want := range []string{"~ service web\n      cost: +€2.00/mo", "+ addon cache\n      cost: +€4.40/mo", "cost: +€6.40/mo (production then €30.00/mo). Estimate."} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestRenderNeeds(t *testing.T) {
	var out bytes.Buffer
	renderNeeds(&out, kusoApi.NeedsView{Hidden: 2, Partial: []string{"backups"}, Total: 1, Items: []kusoApi.NeedItem{{
		ID: "crashing:shop:web:production", Severity: "critical", Project: "shop", Title: "web (production) is down",
		Cause: "It exits.", Impact: "Requests fail.",
		Fixes: []kusoApi.NeedFix{{Label: "Roll back", CLI: "kuso fix rollback shop web"}, {Label: "Set up storage", Link: "/settings/backups", Note: "Needs an admin."}},
	}}})
	got := out.String()
	for _, want := range []string{
		"could not check backups",
		"CRITICAL  web (production) is down  [shop]",
		"fix:    kuso fix rollback shop web  — Roll back",
		"fix:    Set up storage (in the web UI: /settings/backups)",
		"id:     crashing:shop:web:production",
		"2 dismissed",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	out.Reset()
	renderNeeds(&out, kusoApi.NeedsView{})
	if out.String() != "nothing needs you\n" {
		t.Fatalf("empty = %q", out.String())
	}
}
