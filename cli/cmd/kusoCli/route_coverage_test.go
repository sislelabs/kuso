package kusoCli

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// P2: every CLI command the server's route table (clientCoverage in
// server-go/internal/http/client_coverage.go) names exists.
func TestRouteCoverageCommandsExist(t *testing.T) {
	_, file, _, _ := runtime.Caller(0)
	src, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "server-go", "internal", "http", "client_coverage.go"))
	if err != nil {
		t.Fatal(err)
	}
	entries := regexp.MustCompile(`"([A-Z]+ [^"]+)":\s+"cli:([^"]+)"`).FindAllStringSubmatch(string(src), -1)
	if len(entries) < 300 {
		t.Fatalf("only %d cli: entries read; the file format changed?", len(entries))
	}
	for _, e := range entries {
		route, path := e[1], strings.Fields(e[2])
		c, rest, err := rootCmd.Find(path)
		if err != nil || len(rest) > 0 || c.CommandPath() != "kuso "+strings.Join(path, " ") {
			t.Errorf("%s names `kuso %s`, which is not a command", route, e[2])
		}
	}
}
