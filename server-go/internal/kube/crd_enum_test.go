package kube

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"sigs.k8s.io/yaml"
)

// YAML reads a bare off, on, yes or no as a boolean, and the apiserver then
// refuses the word the API and CLI accept.
func TestCRDEnums_HoldOnlyStrings(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../../operator/config/crd/bases/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("find CRDs: %v %v", files, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		checkEnums(t, filepath.Base(f), doc)
	}
}

func checkEnums(t *testing.T, path string, node any) {
	switch n := node.(type) {
	case map[string]any:
		if enum, ok := n["enum"].([]any); ok {
			for _, v := range enum {
				if _, ok := v.(string); !ok {
					t.Errorf("%s.enum holds %v (%T), want strings only: quote it", path, v, v)
				}
			}
		}
		for k, v := range n {
			checkEnums(t, path+"."+k, v)
		}
	case []any:
		for i, v := range n {
			checkEnums(t, fmt.Sprintf("%s[%d]", path, i), v)
		}
	}
}
