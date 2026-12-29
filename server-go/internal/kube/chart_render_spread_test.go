package kube

import (
	"strings"
	"testing"
)

// An autoscaled env that starts at one replica had no spread constraint, so
// "hard" let all its replicas sit on one node.
func TestSpreadHard_AutoscaledFromOne(t *testing.T) {
	for _, c := range []struct {
		name, policy string
		max          string
		spread       bool
	}{{"hard", "hard", "4", true}, {"soft", "soft", "4", false}, {"never above one", "hard", "1", false}} {
		out := renderChart(t, "kusoenvironment", "p-web-production", "--set",
			"project=p,service=p-web,image.repository=r/x,image.tag=1,autoscaling.enabled=true,autoscaling.minReplicas=1,autoscaling.maxReplicas="+c.max+",spreadPolicy="+c.policy)
		if got := strings.Contains(out, "whenUnsatisfiable: DoNotSchedule"); got != c.spread {
			t.Errorf("%s: spread constraint = %v, want %v", c.name, got, c.spread)
		}
		if got := strings.Contains(out, "matchLabelKeys: [pod-template-hash]"); got != c.spread {
			t.Errorf("%s: a deploy with full nodes would hang (matchLabelKeys = %v)", c.name, got)
		}
	}
}
