package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// The skill's setup.md lists the MCP tools an agent can call; it left out
// deploy_image and manage_file. Every tool must be listed, and nothing
// that isn't a tool.
func TestSetupDocListsEveryTool(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	doc, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "skills", "kuso", "references", "setup.md"))
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, m := range regexp.MustCompile("(?m)^- (?:Read|Change)[^:]*: (.*)$").FindAllStringSubmatch(string(doc), -1) {
		for _, n := range regexp.MustCompile("`([a-z_]+)`").FindAllStringSubmatch(m[1], -1) {
			listed[n[1]] = true
		}
	}
	tools := map[string]bool{}
	for _, tool := range listAllTools(t, newFullSurfaceSession(t)) {
		tools[tool.Name] = true
		if !listed[tool.Name] {
			t.Errorf("setup.md doesn't list %s", tool.Name)
		}
	}
	for name := range listed {
		if !tools[name] && name != "confirm" && name != "query" && name != "since" && name != "name" {
			t.Errorf("setup.md lists %s, which is not a tool", name)
		}
	}
}
