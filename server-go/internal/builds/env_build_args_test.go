package builds

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

func TestCreate_BuildArgsOfTheEnvironmentBuiltFor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := fakeService(t,
		seedProject("alpha", "main", "https://github.com/example/alpha", 0),
		seedService("alpha", "web"), seedProductionEnv("alpha", "web"), seedStagingEnv("alpha", "web"))
	if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, "kuso", "alpha-web", func(v *kube.KusoService) error {
		v.Spec.BuildArgs = map[string]string{"API": "https://prod", "MODE": "x"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-staging", func(e *kube.KusoEnvironment) error {
		e.Spec.Overrides = &kube.KusoEnvOverrides{BuildArgs: map[string]string{"API": "https://staging"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const sha = "bcdef0123456789abcdef0123456789abcdef01"
	for _, tc := range []struct {
		name, want string
		req        CreateBuildRequest
	}{
		{"by environment", "https://staging", CreateBuildRequest{Env: "staging", Ref: "1" + sha}},
		{"by branch", "https://staging", CreateBuildRequest{Branch: "develop", Ref: "2" + sha}},
		{"for a preview", "https://staging", CreateBuildRequest{Branch: "pr", Ref: "3" + sha, PreviewEnv: "alpha-web-staging"}},
		{"production", "https://prod", CreateBuildRequest{Ref: "4" + sha}},
	} {
		b, err := s.Create(ctx, "alpha", "web", tc.req)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if b.Spec.BuildArgs["API"] != tc.want || b.Spec.BuildArgs["MODE"] != "x" {
			t.Errorf("%s: build args = %v, want API=%s and the service's others", tc.name, b.Spec.BuildArgs, tc.want)
		}
	}
}
