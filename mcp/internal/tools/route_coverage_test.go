package tools

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"testing"
)

// P2: every MCP tool the server's route table (clientCoverage in
// server-go/internal/http/client_coverage.go) names is registered.
func TestRouteCoverageToolsExist(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	src, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "server-go", "internal", "http", "client_coverage.go"))
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]bool{}
	for _, tool := range listAllTools(t, newFullSurfaceSession(t)) {
		tools[tool.Name] = true
	}
	entries := regexp.MustCompile(`"([A-Z]+ [^"]+)":\s+"mcp:([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(entries) == 0 {
		t.Fatal("no mcp: entries read; the file format changed?")
	}
	for _, e := range entries {
		if !tools[e[2]] {
			t.Errorf("%s names MCP tool %s, which is not registered", e[1], e[2])
		}
	}
}
