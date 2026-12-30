package kube

import (
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// A Job's pod template can't change once it exists, and the run chart's
// init images are chart defaults. v0.62.0 moved the clone image, and every
// sandbox in flight failed its helm upgrade with "field is immutable".
// A Job that is already there keeps its images; a new one gets the chart's.
func TestKusoRunChart_LiveJobKeepsItsInitImages(t *testing.T) {
	t.Parallel()
	_, file, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(file), "..", "..", "..", "operator", "helm-charts", "kusorun")
	const name, oldWait, oldClone = "alpha-web-sbx", "busybox:1.0", "alpine/git:1.0@sha256:old"

	render := func(t *testing.T, objs map[string]any) map[string]string {
		t.Helper()
		out, err := helmRun(t, "template", name, chart, "--dry-run=server", "--kubeconfig", objectServer(t, objs), "-n", "kuso",
			"--set", "project=alpha,service=web,image.repository=r/web,image.tag=a,command={true}",
			"--set", "mode=sandbox,sandbox.repo.url=https://github.com/a/b,sandbox.repo.ref=main")
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		images := map[string]string{}
		for _, m := range regexp.MustCompile(`(?m)^        - name: (\S+)\n          image: "?([^"\n]+)"?$`).FindAllSubmatch(out, -1) {
			images[string(m[1])] = string(m[2])
		}
		return images
	}

	fresh := render(t, nil)
	if fresh["wait-for-addons"] == "" || fresh["clone"] == "" || fresh["run"] != "r/web:a" {
		t.Fatalf("new Job images = %v", fresh)
	}
	live := map[string]any{"/apis/batch/v1/namespaces/kuso/jobs/" + name: map[string]any{
		"apiVersion": "batch/v1", "kind": "Job", "metadata": map[string]any{"name": name, "namespace": "kuso"},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"initContainers": []map[string]any{{"name": "wait-for-addons", "image": oldWait}, {"name": "clone", "image": oldClone}},
			"containers":     []map[string]any{{"name": "run", "image": "r/web:a"}},
		}}},
	}}
	kept := render(t, live)
	if kept["wait-for-addons"] != oldWait || kept["clone"] != oldClone || kept["run"] != "r/web:a" {
		t.Errorf("images with a live Job = %v, want the Job's own init images", kept)
	}
}
