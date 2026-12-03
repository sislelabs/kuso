package kusoCli

import (
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

func TestDeployedLines(t *testing.T) {
	t.Parallel()
	for want, out := range map[string]kusoApi.DeployImageResult{
		"deployed r:v2 (sha256:": {Service: "web", Environment: "staging", Image: "r:v2", Digest: "sha256:" + strings.Repeat("a", 64)},
		"already runs r:v2":      {Service: "web", Environment: "staging", Image: "r:v2", Unchanged: true},
		"once its release hook":  {Service: "web", Environment: "staging", Image: "r:v2", Pending: true},
		"did not gate":           {Service: "web", Environment: "staging", Image: "r:v2", ScanPending: true},
	} {
		if got := deployedLines("shop", "deployed", out); !strings.Contains(got, want) || !strings.Contains(got, "shop/web (staging)") {
			t.Errorf("want %q in %q", want, got)
		}
	}
}

func TestOwnImageLines(t *testing.T) {
	t.Parallel()
	env := func(svc, group, own string) map[string]any {
		return map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"kuso.sislelabs.com/env": group}, "annotations": map[string]any{"kuso.sislelabs.com/own-image": own}},
			"spec":     map[string]any{"service": svc, "image": map[string]any{"tag": "v2"}},
		}
	}
	got := ownImageLines([]map[string]any{env("shop-web", "staging", "true"), env("shop-web", "production", ""), env("shop-api", "staging", "true")}, "shop", "web")
	if len(got) != 1 || got[0] != "staging keeps its own image (v2)" {
		t.Errorf("%v", got)
	}
}

// --env must not look like it applied a service-wide flag to one env.
func TestServiceSetEnv_RefusesServiceWideFlags(t *testing.T) {
	cmd := serviceSetTopCmd
	for _, name := range []string{"port", "env", "image-tag"} {
		f := cmd.Flags().Lookup(name)
		if f == nil {
			t.Fatalf("no --%s", name)
		}
		old := f.Value.String()
		t.Cleanup(func() { _ = f.Value.Set(old); f.Changed = false })
	}
	for name, v := range map[string]string{"port": "9000", "env": "staging", "image-tag": "v2"} {
		if err := cmd.Flags().Set(name, v); err != nil {
			t.Fatal(err)
		}
	}
	err := setEnvImage(cmd, "shop", "web", "staging")
	if err == nil || !strings.Contains(err.Error(), "--port applies") ||
		!strings.Contains(err.Error(), "kuso environment override shop web --env staging --set <field>=<value> (here --set port=9000)") {
		t.Errorf("got %v", err)
	}
}
