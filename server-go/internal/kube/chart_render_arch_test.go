package kube

import (
	"strings"
	"testing"
)

// A cluster with amd64 and arm64 nodes: the pod is held to the CPUs its image
// was built for, together with its other placement. A stamp for another tag
// must not hold it, and an unstamped image must render as before kuso
// recorded this, or an upgrade would restart every app.
func TestCharts_PodsFollowTheImagesArch(t *testing.T) {
	t.Parallel()
	for chart, args := range map[string][]string{
		"kusoenvironment": {"--show-only", "templates/deployment.yaml", "--set", "service=p-web"},
		"kusocron":        {"--set", "service=p-web", "--set", "schedule=* * * * *", "--set", "command={true}"},
		"kusorun":         {"--set", "service=p-web", "--set", "command={true}"},
	} {
		render := func(more ...string) string {
			return renderChart(t, chart, "p-web-production", append(append(args, "--set", "project=p,image.repository=r/p/web,image.tag=v2"), more...)...)
		}
		pinned := render("--set", "image.archRef=r/p/web:v2,image.archs={arm64},placement.nodes={n1}")
		if !strings.Contains(pinned, "key: kubernetes.io/arch") || !strings.Contains(pinned, `- "arm64"`) || !strings.Contains(pinned, "key: kubernetes.io/hostname") {
			t.Errorf("%s: a stamped image must hold the pod to its CPU and its node:\n%s", chart, pinned)
		}
		if out := render("--set", "image.archRef=r/p/web:v1,image.archs={arm64}"); strings.Contains(out, "kubernetes.io/arch") {
			t.Errorf("%s: a stamp for another tag still holds the pod", chart)
		}
		if out := render(); strings.Contains(out, "affinity:") {
			t.Errorf("%s: an unstamped image got an affinity:\n%s", chart, out)
		}
	}
}
