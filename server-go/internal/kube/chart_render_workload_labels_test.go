package kube

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// helmRenderAll renders every template of the kusoenvironment chart with
// values, as the helm-operator would for an env CR's spec.
func helmRenderAll(t *testing.T, release string, values map[string]any) string {
	t.Helper()
	helmBin, err := exec.LookPath("helm")
	if err != nil {
		t.Skip("helm not found on PATH; skipping chart render test")
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "values.json")
	if err := os.WriteFile(f, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(helmBin, "template", release, chartDir(t), "--namespace", "kuso", "-f", f,
		"--api-versions", "traefik.io/v1alpha1/Middleware").CombinedOutput()
	if err != nil {
		t.Fatalf("helm template failed: %v\n%s", err, out)
	}
	return string(out)
}

// workloadLabelMatrix is the env shapes chart-check renders, so the pin is
// checked against every branch of the templates.
func workloadLabelMatrix() map[string]map[string]any {
	env := map[string]any{
		"project": "alpha", "service": "alpha-web", "kind": "production",
		"image": map[string]any{"repository": "registry.local/alpha/web", "tag": "abc123"},
		"host":  "web.example.com", "tlsHosts": []string{"web.example.com"},
	}
	with := func(extra map[string]any) map[string]any {
		out := maps.Clone(env)
		maps.Copy(out, extra)
		return out
	}
	return map[string]map[string]any{
		"production": env,
		"scaled": with(map[string]any{"replicaCount": 2,
			"autoscaling": map[string]any{"enabled": true, "minReplicas": 2, "maxReplicas": 4}}),
		"rwo":     with(map[string]any{"volumes": []any{map[string]any{"name": "data", "mountPath": "/data", "size": "1Gi"}}}),
		"sleepy":  with(map[string]any{"sleep": map[string]any{"enabled": true}}),
		"worker":  with(map[string]any{"runtime": "worker"}),
		"maint":   with(map[string]any{"maintenance": map[string]any{"enabled": true, "message": "back soon"}}),
		"custom":  with(map[string]any{"kind": "custom", "envScope": "staging"}),
		"preview": with(map[string]any{"kind": "preview", "envScope": "preview-pr-7"}),
		"isolated": with(map[string]any{"envScope": "staging", "envFromSecrets": []string{"alpha-db-staging-conn", "alpha-web-secrets"},
			"subscribedAddons": []string{"db"}}),
	}
}

// rolloutConfigLine is the Deployment's rollout-config annotation: a dump
// of the values on the Deployment's own metadata (not its pod template), so
// it changes with any new value without rolling a pod.
var rolloutConfigLine = regexp.MustCompile(`(?m)^    kuso\.sislelabs\.com/rollout-config: .*\n`)

func withoutRolloutConfig(render string) string {
	return rolloutConfigLine.ReplaceAllString(render, "")
}

// Env CRs without workloadLabels render exactly as before the pin existed:
// the derivation falls through to spec.service and spec.kind, so an upgrade
// rolls no pod. A pin equal to those values renders the same objects.
func TestKusoEnvironmentChart_WorkloadLabelsUnsetIsUnchanged(t *testing.T) {
	t.Parallel()
	for name, values := range workloadLabelMatrix() {
		base := helmRenderAll(t, "alpha-web-"+name, values)
		if !rolloutConfigLine.MatchString(base) {
			t.Fatalf("%s: no rollout-config annotation in the render; update rolloutConfigLine", name)
		}
		for label, pin := range map[string]any{
			"empty":   map[string]any{},
			"same":    map[string]any{"service": values["service"], "kind": values["kind"]},
			"nullish": map[string]any{"service": "", "kind": ""},
		} {
			v := maps.Clone(values)
			v["workloadLabels"] = pin
			if got := helmRenderAll(t, "alpha-web-"+name, v); withoutRolloutConfig(got) != withoutRolloutConfig(base) {
				t.Errorf("%s: workloadLabels=%s changed the render", name, label)
			}
		}
	}
}

// spec.overrides is server bookkeeping: it must not change a rendered byte,
// the Deployment's rollout-config included.
func TestKusoEnvironmentChart_OverridesRenderNothing(t *testing.T) {
	t.Parallel()
	for name, values := range workloadLabelMatrix() {
		base := helmRenderAll(t, "alpha-web-"+name, values)
		v := maps.Clone(values)
		v["overrides"] = map[string]any{"fields": []string{"scale"}, "varsUnset": []string{"X"}, "buildArgs": map[string]any{"A": "b"}}
		if got := helmRenderAll(t, "alpha-web-"+name, v); got != base {
			t.Errorf("%s: spec.overrides changed the render", name)
		}
	}
}

// A migration re-points a legacy copy's env to the base service
// (spec.service, spec.kind) and pins the labels it had. Every rendered
// object but the Deployment's rollout-config must be byte-identical to the
// copy's, or every migrated env rolls its pods.
func TestKusoEnvironmentChart_WorkloadLabelsPinKeepsTheRender(t *testing.T) {
	t.Parallel()
	for name, values := range workloadLabelMatrix() {
		release := "alpha-web-staging-production"
		legacy := maps.Clone(values)
		legacy["service"], legacy["kind"] = "alpha-web-staging", "production"
		before := withoutRolloutConfig(helmRenderAll(t, release, legacy))

		migrated := maps.Clone(values)
		migrated["service"], migrated["kind"] = "alpha-web", "custom"
		if withoutRolloutConfig(helmRenderAll(t, release, migrated)) == before {
			t.Fatalf("%s: re-pointing spec.service/kind did not change the render; the test proves nothing", name)
		}
		migrated["workloadLabels"] = map[string]any{"service": "alpha-web-staging", "kind": "production"}
		if got := withoutRolloutConfig(helmRenderAll(t, release, migrated)); got != before {
			t.Errorf("%s: pinned render differs from the legacy copy's", name)
		}
	}
}
