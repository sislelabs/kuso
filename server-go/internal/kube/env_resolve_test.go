package kube

import (
	"context"
	"errors"
	"testing"
)

func envSeed(name string, labels map[string]string, project, service string) seedObj {
	s := seed(GVREnvironments, "KusoEnvironment", "kuso-lumber", name, map[string]any{
		"project": project,
		"service": service,
	})
	s.obj.SetLabels(labels)
	return s
}

// An env-group ("staging") clones web into KusoService lumber-web-staging
// whose env is lumber-web-staging-production labelled env=staging. Logs,
// env list and pods for `web --env staging` 404'd because they looked for
// a CR named lumber-web-staging.
func TestResolveServiceEnv(t *testing.T) {
	t.Parallel()
	c := fakeClient(t,
		envSeed("lumber-web-production", map[string]string{LabelProject: "lumber", LabelService: "web", LabelEnv: "production"}, "lumber", "lumber-web"),
		envSeed("lumber-web-staging-production", map[string]string{LabelProject: "lumber", LabelService: "web-staging", LabelEnv: "staging"}, "lumber", "lumber-web-staging"),
		envSeed("lumber-web-pr-7", map[string]string{LabelProject: "lumber", LabelService: "web", LabelEnv: "preview-pr-7"}, "lumber", "lumber-web"),
		envSeed("lumber-api-production", nil, "lumber", "lumber-api"),
		// site has its own staging env AND a clone: its own env wins.
		envSeed("lumber-site-staging", map[string]string{LabelProject: "lumber", LabelService: "site", LabelEnv: "staging"}, "lumber", "lumber-site"),
		envSeed("lumber-site-staging-production", map[string]string{LabelProject: "lumber", LabelService: "site-staging", LabelEnv: "staging"}, "lumber", "lumber-site-staging"),
		// Same-namespace CR named like a lumber env but owned elsewhere.
		envSeed("lumber-web-qa", map[string]string{LabelProject: "lumber", LabelEnv: "qa"}, "other", "lumber-web"),
		envSeed("lumber-web-qa-production", map[string]string{LabelProject: "lumber", LabelEnv: "qa"}, "other", "lumber-web-qa"),
	)
	ctx := context.Background()
	cases := []struct{ service, env, want string }{
		{"web", "staging", "lumber-web-staging-production"},
		{"web", "", "lumber-web-production"},
		{"web", "production", "lumber-web-production"},
		{"web-staging", "production", "lumber-web-staging-production"},
		{"web-staging", "staging", "lumber-web-staging-production"},
		{"lumber-web-staging", "production", "lumber-web-staging-production"},
		{"site", "staging", "lumber-site-staging"},
		{"web", "preview-pr-7", "lumber-web-pr-7"},
		{"web", "lumber-web-production", "lumber-web-production"},
		{"api", "production", "lumber-api-production"},
		{"web", "qa", ""},
		{"api", "staging", ""},
		{"api", "lumber-web-production", ""},
	}
	for _, tc := range cases {
		got, err := c.ResolveServiceEnv(ctx, "kuso-lumber", "lumber", tc.service, tc.env)
		if tc.want == "" {
			if !errors.Is(err, ErrEnvNotFound) {
				t.Errorf("%s --env %q: want ErrEnvNotFound, got %v (%v)", tc.service, tc.env, got, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s --env %q: %v", tc.service, tc.env, err)
			continue
		}
		if got.Name != tc.want {
			t.Errorf("%s --env %q: got %s, want %s", tc.service, tc.env, got.Name, tc.want)
		}
	}
}

func TestServiceEnvRef(t *testing.T) {
	t.Parallel()
	c := fakeClient(t, envSeed("lumber-web-staging-production", nil, "lumber", "lumber-web-staging"))
	e, err := c.GetKusoEnvironment(context.Background(), "kuso-lumber", "lumber-web-staging-production")
	if err != nil {
		t.Fatal(err)
	}
	short, suffix, ok := ServiceEnvRef("lumber", e)
	if !ok || short != "web-staging" || suffix != "production" {
		t.Fatalf("got (%q, %q, %v)", short, suffix, ok)
	}
}
