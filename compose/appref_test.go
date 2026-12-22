package compose

import (
	"context"
	"strings"
	"testing"
)

// Compose services call each other by name. That name doesn't resolve in
// kuso, so it becomes a reference where one fits and is flagged otherwise,
// and a service behind a profile is named rather than dropped.
func TestConvert_AppServiceAddressesAndProfiles(t *testing.T) {
	proj, err := Parse(context.Background(), []byte(`
services:
  web:
    image: ghcr.io/me/web
    ports: ["3000:3000"]
    environment:
      API_URL: http://api:4000
      API_PATH_URL: http://api:4000/v1
      API_HOST: api
      API_PORT: "4000"
      API_ADDR: api:4000
      OLD_ADMIN_URL: http://api:9000
      WS_URL: ws://api:4000
      SEARCH_HOST: search
      SCHED_URL: http://sched
      ROLE: web
      OTHER: http://example.com
  api:
    image: ghcr.io/me/api
  search:
    image: ghcr.io/me/search
    expose: ["7700"]
  sched:
    image: ghcr.io/me/sched
    profiles: [jobs]
`), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	doc, rep := Convert(proj, "shop")
	services := map[string]Service{}
	for _, s := range doc.Services {
		services[s.Name] = s
	}
	for k, want := range map[string]string{
		"API_URL": "${{ api.URL }}", "API_PATH_URL": "http://api:4000/v1", "API_HOST": "${{ api.HOST }}", "API_PORT": "${{ api.PORT }}",
		"API_ADDR": "api:4000", "OLD_ADMIN_URL": "http://api:9000", "WS_URL": "ws://api:4000",
		"SEARCH_HOST": "${{ search.HOST }}", "SCHED_URL": "http://sched", "ROLE": "web", "OTHER": "http://example.com",
	} {
		if got := services["web"].Env[k]; got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if services["api"].Port != 4000 {
		t.Errorf("api port = %d, want 4000 from its callers", services["api"].Port)
	}
	flagged := map[string]bool{}
	for _, n := range rep.Notes {
		if n.Action == ActionFlag {
			flagged[n.Service] = true
			for _, k := range []string{"API_PATH_URL", "API_ADDR", "OLD_ADMIN_URL", "WS_URL", "SEARCH_HOST", "SCHED_URL", "ROLE", "OTHER", "API_URL"} {
				if strings.HasPrefix(n.Detail, "env "+k+"=") || strings.HasPrefix(n.Detail, "env "+k+" ") {
					flagged[k] = true
				}
			}
		}
	}
	for _, k := range []string{"sched", "API_PATH_URL", "API_ADDR", "OLD_ADMIN_URL", "WS_URL", "SEARCH_HOST", "SCHED_URL"} {
		if !flagged[k] {
			t.Errorf("%s is not flagged: %+v", k, rep.Notes)
		}
	}
	for _, k := range []string{"ROLE", "OTHER", "API_URL"} {
		if flagged[k] {
			t.Errorf("%s is flagged and needs nothing", k)
		}
	}
}
