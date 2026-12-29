package platformharden

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	"sigs.k8s.io/yaml"

	"github.com/sislelabs/kuso/deploy"
)

// install.sh applies deploy/prometheus.yaml on every run and Run patches it
// at boot. Where the two differed, each run replaced the pod twice, and its
// metrics with it (they live on an emptyDir).
func TestShippedPrometheusNeedsNoHardening(t *testing.T) {
	raw, err := deploy.FS.ReadFile("prometheus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var dep appsv1.Deployment
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		if strings.Contains(doc, "kind: Deployment") {
			if err := yaml.Unmarshal([]byte(doc), &dep); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tg := range defaults {
		if tg.Deployment != "kuso-prometheus" {
			continue
		}
		patch, fields := buildPatch(&dep, tg, true)
		before, err := json.Marshal(dep)
		if err != nil {
			t.Fatal(err)
		}
		pb, err := json.Marshal(patch)
		if err != nil {
			t.Fatal(err)
		}
		after, err := strategicpatch.StrategicMergePatch(before, pb, appsv1.Deployment{})
		if err != nil {
			t.Fatal(err)
		}
		var got appsv1.Deployment
		if err := json.Unmarshal(after, &got); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got.Spec.Template, dep.Spec.Template) {
			t.Errorf("hardening changes the pod template of deploy/prometheus.yaml: %v", fields)
		}
		return
	}
	t.Fatal("kuso-prometheus is not a hardening target")
}
