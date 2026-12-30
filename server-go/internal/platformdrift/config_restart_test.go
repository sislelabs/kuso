package platformdrift

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Readers without the annotation, by the sha of the config they shipped with:
// adding it would restart the build daemon and the control plane's pooler for
// nothing. Whoever changes one of these configs adds it.
var unstampedReaders = map[string]string{
	"DaemonSet/kuso-buildkitd":  "22999a46dbe2c986",
	"Deployment/kuso-pgbouncer": "4ca5e06d03775be2",
	// One sh process loops over the script it read at start, so a new
	// script only runs after a restart, like the other two.
	"DaemonSet/kuso-pkg-probe": "53483cb32224840c",
}

// Applying a changed ConfigMap restarts nothing by itself, and once the
// ConfigMap matches, health has nothing left to report: a process that reads
// its config at start would keep running with the old one.
func TestConfigRestartsItsReaders(t *testing.T) {
	ms, err := loadShipped()
	if err != nil {
		t.Fatal(err)
	}
	shas := map[string]string{}
	for _, m := range ms {
		if m.obj.GetKind() == "ConfigMap" {
			b, err := json.Marshal(m.obj.Object["data"])
			if err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(b)
			shas[m.obj.GetName()] = hex.EncodeToString(sum[:8])
		}
	}
	readers := 0
	for _, m := range ms {
		vols, _, _ := unstructured.NestedSlice(m.obj.Object, "spec", "template", "spec", "volumes")
		for _, v := range vols {
			vm, _ := v.(map[string]any)
			name, _, _ := unstructured.NestedString(vm, "configMap", "name")
			want, shipped := shas[name]
			if !shipped {
				continue
			}
			readers++
			id := m.obj.GetKind() + "/" + m.obj.GetName()
			got, _, _ := unstructured.NestedString(m.obj.Object, "spec", "template", "metadata", "annotations", configSha)
			if pinned, ok := unstampedReaders[id]; ok && got == "" {
				if pinned != "" && pinned != want {
					t.Errorf("%s: %s changed and nothing restarts %s; add the annotation %s: %q to its pod template", m.file, name, id, configSha, want)
				}
				continue
			}
			if got != want {
				t.Errorf("%s: %s reads %s; its pod template needs %s: %q (has %q)", m.file, id, name, configSha, want, got)
			}
		}
	}
	if readers < 4 {
		t.Errorf("only %d workloads read a shipped ConfigMap; the check lost them", readers)
	}
}
