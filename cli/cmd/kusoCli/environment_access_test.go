package kusoCli

import (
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
	if got := envAccessLines(a); got != "password:    off\nmaintenance: off\n" {
		t.Errorf("got %q", got)
	}
	a.Password.Enabled, a.Password.Username = true, "team"
	a.Maintenance = kusoApi.EnvMaintenance{Enabled: true, Message: "Back soon", RetryAfterSeconds: 1800}
	if got := envAccessLines(a); got != "password:    on (user team)\nmaintenance: on (retry after 30m0s): Back soon\n" {
		t.Errorf("got %q", got)
	}
}
