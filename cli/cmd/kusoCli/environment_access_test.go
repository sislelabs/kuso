package kusoCli

import (
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestEnvStatusLabelMaintenance(t *testing.T) {
	on := map[string]any{"maintenance": map[string]any{"enabled": true}}
	off := map[string]any{"maintenance": map[string]any{"enabled": false}}
	for _, c := range []struct {
		spec  map[string]any
		state string
		want  string
	}{
		{on, "running", "Maintenance"},
		{on, "sleeping", "Sleeping"},
		{on, "crashlooping", "Failing"},
		{on, "stopped", "Stopped"},
		{off, "running", "Live"},
		{nil, "running", "Live"},
	} {
		if got := envStatusLabel(c.spec, map[string]any{"state": c.state}); got != c.want {
			t.Errorf("%v %s: got %q, want %q", c.spec, c.state, got, c.want)
		}
	}
}

func TestEnvAccessLabel(t *testing.T) {
	for want, spec := range map[string]map[string]any{
		"":                      {},
		"password":              {"basicAuthSecret": "x-ingress-auth"},
		"maintenance":           {"maintenance": map[string]any{"enabled": true}},
		"password, maintenance": {"basicAuthSecret": "x", "maintenance": map[string]any{"enabled": true}},
	} {
		if got := envAccessLabel(spec); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}

func TestEnvAccessLines(t *testing.T) {
	var a kusoApi.EnvAccess
	if got := envAccessLines(a); got != "password:    off\nallowed ips: off\nmaintenance: off\n" {
		t.Errorf("got %q", got)
	}
	a.Password.Enabled, a.Password.Username = true, "team"
	a.Maintenance = kusoApi.EnvMaintenance{Enabled: true, Message: "Back soon", RetryAfterSeconds: 1800}
	if got := envAccessLines(a); got != "password:    on (user team)\nallowed ips: off\nmaintenance: on (retry after 30m0s): Back soon\n" {
		t.Errorf("got %q", got)
	}
}

func TestAllowListLine(t *testing.T) {
	l := kusoApi.EnvIPAllowList{Enabled: true, Ranges: []string{"203.0.113.7/32"}, Applied: true}
	if got := allowListLine(l); got != "203.0.113.7/32" {
		t.Error(got)
	}
	l.Applied, l.BehindProxy, l.ProxyReason, l.DirectReason = false, true, "trusts no proxy", "not this one"
	if got := allowListLine(l); !strings.Contains(got, "NOT in place") || !strings.Contains(got, "trusts no proxy") || strings.Contains(got, "not this one") {
		t.Error(got)
	}
}

func TestPreviewPasswordLine(t *testing.T) {
	if got := previewPasswordLine(kusoApi.PreviewPassword{Total: 2}); got != "password: off (2 live previews are public)\n" {
		t.Error(got)
	}
	if got := previewPasswordLine(kusoApi.PreviewPassword{Enabled: true, Username: "team", Previews: 1, Total: 2}); got != "password: on (user team), in front of 1 of 2 live previews\n" {
		t.Error(got)
	}
}
