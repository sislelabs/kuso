package builds

import (
	"reflect"
	"testing"

	"kuso/server/internal/kube"
)

func TestWaveSummaryCardLinksTheSite(t *testing.T) {
	t.Parallel()
	all := waveOf("succeeded", "succeeded", "succeeded")
	members := waveMembers(&all[0], all)
	with := func(label string, urls ...string) waveMemberResult {
		r := ok(label)
		r.URLs = urls
		return r
	}
	none := func(*kube.KusoBuild) waveMemberResult { return waveMemberResult{} }
	results := map[string]waveMemberResult{
		"b-acorn-api": with("api", "https://t.example.com"),
		"b-acorn-cms": with("cms"),
		"b-acorn-web": with("web", "https://example.com"),
	}
	check := func(name string, want []EnvelopeLink) {
		t.Helper()
		if got := waveSummaryCard(&all[0], members, results, none).Links; !reflect.DeepEqual(got, want) {
			t.Errorf("%s: links = %+v, want %+v", name, got, want)
		}
	}
	check("frontend only", []EnvelopeLink{{"Open example.com", "https://example.com"}})
	results["b-acorn-web"] = waveMemberResult{Phase: "failed", Label: "web", URLs: []string{"https://example.com"}}
	check("frontend failed", []EnvelopeLink{{"Open t.example.com", "https://t.example.com"}})
	results["b-acorn-api"] = with("api")
	check("no public site", nil)
}
