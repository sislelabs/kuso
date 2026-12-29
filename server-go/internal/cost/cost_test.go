package cost

import (
	"testing"

	"kuso/server/internal/kube"
)

func TestFromSettings_MonthlyWinsHourlyScales(t *testing.T) {
	t.Parallel()
	r := FromSettings(map[string]any{"cost": map[string]any{
		"cpuPerHour": 0.01, "memGBPerMonth": 3.0, "diskGBPerMonth": 0.1, "currency": "EUR",
	}})
	if r.CPUMonth != 7.3 || r.MemGiBMonth != 3 || r.DiskGiBMonth != 0.1 || r.Currency != "EUR" {
		t.Fatalf("rates = %+v", r)
	}
	if FromSettings(nil).Priced() {
		t.Fatal("no settings must be unpriced")
	}
}

func TestEstimate_MoneyAndUnits(t *testing.T) {
	t.Parallel()
	u := Usage{CPUMilli: 500, MemBytes: 1 << 30, DiskBytes: 10 << 30}
	priced := Rates{CPUMonth: 10, MemGiBMonth: 4, DiskGiBMonth: 0.1, Currency: "EUR"}
	e := priced.Estimate(u)
	if e.Monthly == nil || *e.Monthly != 10 || e.Text != "€10.00/mo" {
		t.Fatalf("priced = %+v (%v)", e, *e.Monthly)
	}
	e = Rates{}.Estimate(u)
	if e.Monthly != nil || e.Text != "0.5 vCPU, 1 GiB memory, 10 GiB disk" {
		t.Fatalf("unpriced = %+v", e)
	}
}

func TestDelta(t *testing.T) {
	t.Parallel()
	before := Usage{CPUMilli: 100, MemBytes: 256 << 20}
	after := Usage{CPUMilli: 350, MemBytes: 768 << 20}
	r := Rates{CPUMonth: 20, MemGiBMonth: 4, Currency: "EUR"}
	if got := r.Delta(before, after); got != "+€7.00/mo" {
		t.Fatalf("priced delta = %q", got)
	}
	if got := r.Delta(after, before); got != "-€7.00/mo" {
		t.Fatalf("negative delta = %q", got)
	}
	if got := (Rates{}).Delta(before, after); got != "+0.25 vCPU, +512 MiB memory" {
		t.Fatalf("unit delta = %q", got)
	}
	if got := r.Delta(after, after); got != "" {
		t.Fatalf("no change = %q", got)
	}
}

func TestEnv_ReplicasStoppedAutoscaleVolumes(t *testing.T) {
	t.Parallel()
	two := 2
	res := map[string]any{"requests": map[string]any{"cpu": "100m", "memory": "256Mi"}}
	s := &kube.KusoEnvironmentSpec{Resources: res, ReplicaCount: &two, Volumes: []kube.KusoVolume{{Name: "data"}, {Name: "big", SizeGi: 10}}}
	if got := Env(s); got != (Usage{CPUMilli: 200, MemBytes: 512 << 20, DiskBytes: 11 << 30}) {
		t.Fatalf("env = %+v", got)
	}
	s.Autoscaling = &kube.KusoAutoscaling{Enabled: true, MinReplicas: 3}
	if got := Env(s).CPUMilli; got != 300 {
		t.Fatalf("autoscaled floor cpu = %d", got)
	}
	s.Stopped = true
	if got := Env(s); got.CPUMilli != 0 || got.DiskBytes != 11<<30 {
		t.Fatalf("stopped env still holds its disks only: %+v", got)
	}
}

func TestRequests_LimitFallback(t *testing.T) {
	t.Parallel()
	cpu, mem := Requests(map[string]any{"limits": map[string]any{"cpu": "1", "memory": "1Gi"}, "requests": map[string]any{"memory": "512Mi"}})
	if cpu != 1000 || mem != 512<<20 {
		t.Fatalf("cpu=%d mem=%d", cpu, mem)
	}
}

func TestAddon(t *testing.T) {
	t.Parallel()
	if got := Addon(&kube.KusoAddonSpec{Kind: "postgres", Size: "medium", HA: true}); got != (Usage{CPUMilli: 750, MemBytes: 3 * 512 << 20, DiskBytes: 60 << 30}) {
		t.Fatalf("ha postgres = %+v", got)
	}
	if got := Addon(&kube.KusoAddonSpec{Kind: "redis", StorageSize: "2Gi"}); got != (Usage{CPUMilli: 100, MemBytes: 256 << 20, DiskBytes: 2 << 30}) {
		t.Fatalf("small redis = %+v", got)
	}
	if got := Addon(&kube.KusoAddonSpec{Kind: "postgres", Size: "tiny"}); got != (Usage{CPUMilli: 50, MemBytes: 96 << 20, DiskBytes: 5 << 30}) {
		t.Fatalf("tiny postgres = %+v", got)
	}
	if got := Addon(&kube.KusoAddonSpec{Kind: "redpanda", Size: "tiny"}); got.MemBytes != 256<<20 {
		t.Fatalf("tiny renders as small for redpanda: %+v", got)
	}
	if got := Addon(&kube.KusoAddonSpec{Kind: "valkey", HA: true}); got.CPUMilli != 100 {
		t.Fatalf("kinds without HA run one pod: %+v", got)
	}
	if !Addon(&kube.KusoAddonSpec{Kind: "postgres", UseInstanceAddon: "pg"}).IsZero() {
		t.Fatal("instance-shared addon reserves nothing of its own")
	}
}
