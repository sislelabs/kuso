package kube

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

type watchEntry struct {
	Kind                    string `json:"kind"`
	Chart                   string `json:"chart"`
	WatchDependentResources *bool  `json:"watchDependentResources"`
}

func operatorWatches(t *testing.T) (dir string, out []watchEntry) {
	t.Helper()
	dir = filepath.Join(filepath.Dir(chartDir(t)), "..")
	raw, err := os.ReadFile(filepath.Join(dir, "watches.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out) < 6 {
		t.Fatalf("only %d watches parsed", len(out))
	}
	return dir, out
}

func chartTemplates(t *testing.T, dir, chart string) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, chart, "templates", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%s: no templates (%v)", chart, err)
	}
	out := map[string]string{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(raw)
	}
	return out
}

// helm-operator waits for a helm hook with no timeout, so a hook pod that
// can't start holds one of the kind's few workers for good (SC-2). Use a
// plain Job.
func TestWatchedChartsHaveNoHelmHooks(t *testing.T) {
	t.Parallel()
	dir, watches := operatorWatches(t)
	for _, w := range watches {
		for f, body := range chartTemplates(t, dir, w.Chart) {
			if strings.Contains(body, "helm.sh/hook") {
				t.Errorf("%s uses a helm hook", f)
			}
		}
	}
}

// A dependent watch makes helm-operator cache every object of each kind the
// chart renders, cluster-wide and unfiltered (SC-1).
func TestWatchesKeepSecretsOutOfOperatorHeap(t *testing.T) {
	t.Parallel()
	dir, watches := operatorWatches(t)
	for _, w := range watches {
		if w.WatchDependentResources != nil && !*w.WatchDependentResources {
			continue
		}
		if w.Kind != "KusoProject" {
			t.Errorf("%s: set watchDependentResources: false", w.Kind)
		}
		for f, body := range chartTemplates(t, dir, w.Chart) {
			if strings.Contains("\n"+body, "\nkind: Secret") {
				t.Errorf("%s watches dependents and %s renders a Secret", w.Kind, f)
			}
		}
	}
}
