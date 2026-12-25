package kube

import (
	"strings"
	"testing"
)

// podTemplate is the Deployment's pod template: a change to it rolls every pod.
func podTemplate(t *testing.T, sets ...string) string {
	t.Helper()
	dep := docsOfKind(renderEnvWithIngress(t, sets...), "Deployment")
	_, tmpl, ok := strings.Cut(dep, "\n  template:\n")
	if !ok {
		t.Fatalf("no pod template in:\n%s", dep)
	}
	return tmpl
}

// The replicaCount and autoscaling rows of docs/EDIT_SAFETY.md.
func TestKusoEnvironmentChart_ScaleEditsThatRollPods(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		from, to []string
		rolls    bool
	}{
		{"replicaCount 1 -> 2", []string{"replicaCount=1"}, []string{"replicaCount=2"}, true},
		{"replicaCount 2 -> 1", []string{"replicaCount=2"}, []string{"replicaCount=1"}, true},
		{"replicaCount 2 -> 3", []string{"replicaCount=2"}, []string{"replicaCount=3"}, false},
		{"replicaCount 1 -> 0", []string{"replicaCount=1"}, []string{"replicaCount=0"}, false},
		{"autoscaling on", []string{"replicaCount=1"}, []string{"replicaCount=1", "autoscaling.enabled=true", "autoscaling.minReplicas=1", "autoscaling.maxReplicas=3"}, true},
	} {
		if got := podTemplate(t, c.from...) != podTemplate(t, c.to...); got != c.rolls {
			t.Errorf("%s: rolls pods = %v, EDIT_SAFETY.md says %v", c.name, got, c.rolls)
		}
	}
}
