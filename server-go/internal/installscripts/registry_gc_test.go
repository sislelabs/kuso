package installscripts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
)

// Only the container after readonly-on switches writes back on, and it never
// starts when readonly-on fails: the registry then refused every push.
func TestRegistryGCRestoresWritesWhenReadOnlyRollFails(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "deploy", "registry.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var script string
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var cj batchv1.CronJob
		if yaml.Unmarshal([]byte(doc), &cj) == nil && cj.Kind == "CronJob" && cj.Name == "kuso-registry-gc" {
			script = cj.Spec.JobTemplate.Spec.Template.Spec.InitContainers[0].Args[0]
		}
	}
	if script == "" {
		t.Fatal("readonly-on script not found")
	}
	const off = "REGISTRY_STORAGE_MAINTENANCE_READONLY-"
	out, err := sh(t, `kubectl() { echo "kubectl $*"; case "$*" in *"rollout status"*) return 1 ;; esac; }`+"\n"+script)
	if err == nil || !strings.Contains(out, off) {
		t.Errorf("failed roll: err=%v\n%s", err, out)
	}
	if out, err = sh(t, `kubectl() { echo "kubectl $*"; }`+"\n"+script); err != nil || strings.Contains(out, off) {
		t.Errorf("GC must start read-only: err=%v\n%s", err, out)
	}
	if out, _ = sh(t, `kubectl() { echo "kubectl $*"; case "$*" in *"rollout status"*) sleep 5 ;; esac; }`+"\n(sleep 1; kill -TERM $$) &\n"+script); !strings.Contains(out, off) {
		t.Errorf("terminated while waiting:\n%s", out)
	}
}
