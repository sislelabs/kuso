package kube

import (
	"strings"
	"testing"
)

// A sandbox renders as a sleeping Job with a size-capped workspace, its
// checkout in an init container that alone sees the clone token, and no
// ServiceAccount token. A plain run renders none of it.
func TestKusoRunChart_Sandbox(t *testing.T) {
	t.Parallel()
	out := helmTemplateRun(t, "mode=sandbox", "sandbox.storage=2Gi",
		"sandbox.repo.url=https://github.com/acme/web", "sandbox.repo.ref=main", "sandbox.repo.private=true",
		"envScope=qa", "envFromSecrets[0]=alpha-db-qa-conn")
	for _, want := range []string{
		`kuso.sislelabs.com/sandbox: "true"`,
		`sizeLimit: "2Gi"`,
		`workingDir: /workspace/src`,
		`- name: clone`,
		`name: "alpha-web-run-abc-git-token"`,
		`automountServiceAccountToken: false`,
		`terminationGracePeriodSeconds: 5`,
		`kuso.sislelabs.com/env: "qa"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("sandbox render lacks %q:\n%s", want, out)
		}
	}
	run := out[strings.Index(out, "containers:\n        - name: run"):]
	if strings.Contains(run, "KUSO_GIT_TOKEN") || strings.Contains(run, "git-token") {
		t.Errorf("the sandbox container sees the clone token:\n%s", run)
	}
	if !strings.Contains(podTemplateLabels(t, out), `kuso.sislelabs.com/sandbox: "true"`) {
		t.Error("the pod is not labelled a sandbox")
	}

	public := helmTemplateRun(t, "mode=sandbox", "sandbox.repo.url=https://github.com/acme/web", "sandbox.repo.ref=main")
	if strings.Contains(public, "git-token") || !strings.Contains(public, `sizeLimit: "5Gi"`) {
		t.Errorf("public checkout render:\n%s", public)
	}

	plain := helmTemplateRun(t)
	for _, never := range []string{"sandbox", "workspace", "- name: clone", "terminationGracePeriodSeconds"} {
		if strings.Contains(plain, never) {
			t.Errorf("a run renders %q:\n%s", never, plain)
		}
	}
}
