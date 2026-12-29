package uptime

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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

func TestSampleIngress_LeavesSleepersAlone(t *testing.T) {
	t.Parallel()
	ts := BuildTargets([]kube.KusoProject{{ObjectMeta: metav1.ObjectMeta{Name: "shop"}}},
		[]kube.KusoService{svcCR("shop", "web", func(s *kube.KusoService) { s.Spec.Sleep = &kube.KusoServiceSleep{Enabled: true} }), svcCR("shop", "api", nil)},
		[]kube.KusoEnvironment{
			envCR("shop", "web", func(e *kube.KusoEnvironment) { e.Spec.Host = "web.example.com" }),
			envCR("shop", "api", func(e *kube.KusoEnvironment) { e.Spec.Host = "api.example.com" }),
		},
		map[string]Workload{"kuso/shop-web-production": {Exists: true, Replicas: 1}, "kuso/shop-api-production": {Exists: true, Replicas: 1}}, nil)
	res := map[string]Result{}
	for _, tg := range ts {
		res[tg.Key()] = Result{OK: true}
	}
	if got := sampleIngress(ts, res); len(got) != 1 || got[0].Service != "api" {
		t.Errorf("sampled %+v, want only api", got)
	}
}
