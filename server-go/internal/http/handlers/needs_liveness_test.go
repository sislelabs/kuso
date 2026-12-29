package handlers

import (
	"io"
	"log/slog"
	"strings"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
	"kuso/server/internal/playbooks"
	"kuso/server/internal/projects"
)

// A service its liveness check keeps stopping was listed as "the app starts
// and then exits": the fix is the health check, not the app or a restart.
func TestNeedsWorkloads_LivenessKillPointsAtTheHealthCheck(t *testing.T) {
	t.Parallel()
	cs := fake.NewSimpleClientset(needsPod("web", "shop-web-staging", "CrashLoopBackOff", false))
	cls := failures.Classification{Kind: failures.KindHealthcheckFailed, Summary: "The health check (GET /x) kept failing, so the app was stopped and restarted."}
	h := &ProjectsHandler{Kube: &kube.Client{Clientset: cs}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Svc: crashReportSvc{report: &projects.CrashReport{Classification: &cls, StoppedByHealthcheck: true}}}
	spec := &kube.KusoEnvironmentSpec{Healthcheck: &kube.KusoHealthcheck{Path: "/x", Port: 9999}}
	envs := map[string]needsEnv{"kuso/shop-web-staging": {project: "shop", service: "web", env: "staging", spec: spec}}
	items, err := h.needsWorkloads(t.Context(), envs)
	if err != nil || len(items) != 1 {
		t.Fatalf("items = %+v, err %v", items, err)
	}
	it := items[0]
	if !strings.Contains(it.Cause, "health check (GET /x)") {
		t.Fatalf("cause = %q", it.Cause)
	}
	if it.Fixes[0].CLI != "kuso service test-healthcheck shop web --path /x --port 9999 --env staging" ||
		it.Fixes[1].CLI != "kuso service set shop web --healthcheck-path ''" {
		t.Fatalf("fixes = %+v", it.Fixes)
	}
	for _, f := range it.Fixes {
		if f.Playbook == playbooks.Restart {
			t.Fatalf("a restart can't fix a failing health check: %+v", it.Fixes)
		}
	}
}
