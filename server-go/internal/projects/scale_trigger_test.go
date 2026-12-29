package projects

import (
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// 70% of 250m is far less than 70% of 500m: halving a reservation doubled the
// pods with nothing said.
func TestScaleTriggerWarning(t *testing.T) {
	cpu := func(v string) map[string]any {
		if v == "" {
			return nil
		}
		return map[string]any{"requests": map[string]any{"cpu": v}}
	}
	scale := func(hi, target int) *kube.KusoScaleSpec {
		sc := &kube.KusoScaleSpec{Max: hi, TargetCPU: target}
		sc.SetMin(1)
		return sc
	}
	for _, c := range []struct {
		name          string
		was, is       string
		before, after *kube.KusoScaleSpec
		want          string
	}{
		{"halved", "500m", "250m", scale(5, 70), scale(5, 70), "175m on average, before it was 350m; a CPU target of 140%"},
		{"target raised with it", "500m", "250m", scale(5, 70), scale(5, 140), ""},
		{"a little lower", "500m", "400m", scale(5, 70), scale(5, 70), ""},
		{"raised", "250m", "500m", scale(5, 70), scale(5, 70), ""},
		{"removed, so the chart's 100m", "1", "", scale(5, 70), scale(5, 70), "70m on average"},
		{"doesn't autoscale", "500m", "250m", scale(1, 70), scale(1, 70), ""},
	} {
		got := ScaleTriggerWarning(cpu(c.was), cpu(c.is), c.before, c.after)
		if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q in it", c.name, got, c.want)
		}
	}
}

func TestTargetCPUAbove100(t *testing.T) {
	for v, ok := range map[int]bool{100: true, 140: true, 1000: true, 1001: false, -1: false} {
		if err := validateScalePatch(&PatchScaleRequest{TargetCPU: &v}); (err == nil) != ok || (!ok && !errors.Is(err, ErrInvalid)) {
			t.Errorf("targetCPU %d: %v", v, err)
		}
	}
}
