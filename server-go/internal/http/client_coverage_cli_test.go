package http

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// r9b:L5: a parameterless route the table says a CLI command reaches is
// spelled whole in the CLI's source. `kuso logout`, `kuso import compose`
// and `kuso migrate coolify` were named for routes the CLI never calls.
// Routes with {params} are left out: the CLI builds those paths in pieces.
func TestClientCoverageCLIRoutesAreCalled(t *testing.T) {
	t.Parallel()
	var src strings.Builder
	root := filepath.Join("..", "..", "..", "cli")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(p)
		src.Write(b)
		return err
	})
	if err != nil {
		t.Skipf("cli source not readable: %v", err)
	}
	cli := src.String()
	for route, v := range clientCoverage {
		kind, what, _ := strings.Cut(v, ":")
		if kind != "cli" || what == "api" {
			continue
		}
		_, path, _ := strings.Cut(route, " ")
		if !strings.Contains(path, "{") && !strings.Contains(cli, `"`+path+`"`) && !strings.Contains(cli, `"`+path+`?`) {
			t.Errorf("%s names `kuso %s`, but the CLI never calls %s", route, what, path)
		}
	}
}
