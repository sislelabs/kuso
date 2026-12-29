package logship

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// A production release hook's pod has no env-group label and no helm
// release, so its output was stored with no env: `logs search --env
// production` and the Logs tab never showed a failed migration's output.
func TestPodEnvOfAReleaseHook(t *testing.T) {
	t.Parallel()
	s := &Shipper{envGroup: func(_ context.Context, _, cr string) string {
		return map[string]string{"p-web-production": "production", "p-web-staging-production": "staging"}[cr]
	}}
	for _, c := range []struct {
		name         string
		labels       map[string]string
		env, envName string
	}{
		{"release hook", map[string]string{kube.LabelReleaseEnv: "p-web-production"}, "production", "p-web-production"},
		{"env pod", map[string]string{"app.kubernetes.io/name": "kusoenvironment", "app.kubernetes.io/instance": "p-web-staging-production"}, "staging", "p-web-staging-production"},
		{"labelled release hook", map[string]string{kube.LabelEnv: "staging", kube.LabelReleaseEnv: "p-web-staging-production"}, "staging", "staging"},
		{"unknown", map[string]string{}, "", ""},
	} {
		env, envName := s.podEnv(context.Background(), "kuso", c.labels)
		if env != c.env || envName != c.envName {
			t.Errorf("%s: (%q, %q), want (%q, %q)", c.name, env, envName, c.env, c.envName)
		}
	}
}
