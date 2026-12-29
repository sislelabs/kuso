package kube

import (
	"strings"
	"testing"
)

func TestLivenessAndStopGrace_OnlyWhereSet(t *testing.T) {
	render := func(sets string) string {
		return renderChart(t, "kusoenvironment", "p-web-production", "--show-only", "templates/deployment.yaml", "--set",
			"project=p,service=p-web,image.repository=r/x,image.tag=1,healthcheck.path=/health"+sets)
	}
	liveness := func(out string) string {
		_, rest, _ := strings.Cut(out, "livenessProbe:")
		probe, _, _ := strings.Cut(rest, "startupProbe:")
		return probe
	}
	old := render("")
	if p := liveness(old); !strings.Contains(p, `path: "/health"`) || !strings.Contains(p, "failureThreshold: 3") || strings.Contains(old, "terminationGracePeriodSeconds") {
		t.Errorf("an env without the settings renders differently:\n%s", old)
	}
	out := render(",healthcheck.livenessPath=/livez,healthcheck.livenessFailureThreshold=12,stopGraceSeconds=300")
	if p := liveness(out); !strings.Contains(p, `path: "/livez"`) || !strings.Contains(p, "failureThreshold: 12") {
		t.Errorf("liveness probe:\n%s", p)
	}
	if !strings.Contains(out, "terminationGracePeriodSeconds: 300") {
		t.Error("no terminationGracePeriodSeconds")
	}
}
