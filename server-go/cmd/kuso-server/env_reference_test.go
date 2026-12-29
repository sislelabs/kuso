package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every KUSO_* variable the server reads is in docs/ENV_REFERENCE.md, and
// the doc lists nothing the code no longer mentions.
func TestEnvReferenceIsComplete(t *testing.T) {
	t.Parallel()
	doc, err := os.ReadFile("../../../docs/ENV_REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^\\| `(KUSO_[A-Z0-9_]+)`").FindAllStringSubmatch(string(doc), -1) {
		documented[m[1]] = true
	}
	read := regexp.MustCompile(`(?:[eE]nv[A-Za-z]*)\("(KUSO_[A-Z0-9_]+)"`)
	any := regexp.MustCompile(`KUSO_[A-Z0-9_]+`)
	mentioned := map[string]bool{}
	for _, root := range []string{".", "../../internal"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, n := range any.FindAllString(string(src), -1) {
				mentioned[n] = true
			}
			for _, m := range read.FindAllStringSubmatch(string(src), -1) {
				if name := m[1]; !documented[name] && !strings.HasPrefix(name, "KUSO_TEST_") {
					t.Errorf("%s reads %s, which is not in docs/ENV_REFERENCE.md", path, name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for n := range documented {
		if !mentioned[n] {
			t.Errorf("docs/ENV_REFERENCE.md lists %s, which no code mentions", n)
		}
	}
}
