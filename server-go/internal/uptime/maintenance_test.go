package uptime

import (
	"testing"

	"kuso/server/internal/kube"
)

// An env in maintenance answers 503 through Traefik on purpose: neither
// the per-service check nor the through-ingress sample may count it.
func TestMaintenancePausesChecks(t *testing.T) {
	t.Parallel()
	build := func(on bool) Target {
		ts := BuildTargets(nil, []kube.KusoService{svcCR("shop", "web", nil)},
			[]kube.KusoEnvironment{envCR("shop", "web", func(e *kube.KusoEnvironment) {
				e.Spec.Host = "web.example.com"
				e.Spec.Maintenance = &kube.KusoMaintenance{Enabled: on}
			})},
			map[string]Workload{"kuso/shop-web-production": {Exists: true, Replicas: 1}}, nil)
		if len(ts) != 1 {
			t.Fatalf("%d targets", len(ts))
		}
		return ts[0]
	}
	on, off := build(true), build(false)
	if on.Paused != PausedMaintenance || off.Paused != "" {
		t.Fatalf("paused: on=%q off=%q", on.Paused, off.Paused)
	}
	res := map[string]Result{on.Key(): {OK: true}}
	if n := len(sampleIngress([]Target{on}, res)); n != 0 {
		t.Errorf("maintenance env sampled through Traefik")
	}
	if n := len(sampleIngress([]Target{off}, res)); n != 1 {
		t.Errorf("sample = %d, want 1", n)
	}
}
