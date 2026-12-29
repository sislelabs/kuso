package handlers

import (
	"testing"

	"kuso/server/internal/projects"
)

// A read token sees the plain values and nothing that is, or may be, a
// secret.
func TestMaskSecretValuesKeepsOnlyPlainValues(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	in := []projects.EnvVar{
		{Name: "LOG_LEVEL", Value: "debug"},
		{Name: "STRIPE_SECRET_KEY", Value: "sk_live_x"},
		{Name: "DATABASE_URL", ValueFrom: map[string]any{"secretKeyRef": map[string]any{"name": "db-conn", "key": "URL"}}, Value: "postgres://u:p@h/d"},
		{Name: "APP_URL", Value: "https://shop.example", Source: "managed-secret", Plain: &yes},
		{Name: "SESSION_KEY", Value: "abc", Source: "managed-secret", Plain: &no},
		{Name: "OLD", Value: "abc", Source: "managed-secret"},
		{Name: "DB_PASSWORD", Value: "pw", Source: "addon-secret"},
		{Name: "CACHE_URL", Value: "redis://default:pw@cache:6379"},
		{Name: "ALERTS", Value: "https://hooks.slack.com/services/T/B/x", Source: "managed-secret", Plain: &yes},
	}
	want := map[string]string{"LOG_LEVEL": "debug", "APP_URL": "https://shop.example"}
	for _, e := range maskSecretValues(in) {
		if w, ok := want[e.Name]; ok && e.Value != w || !ok && e.Value != envMaskSentinel {
			t.Errorf("%s = %q", e.Name, e.Value)
		}
	}
	if in[1].Value != "sk_live_x" {
		t.Error("maskSecretValues changed its input")
	}
}
