package backup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEngineScriptsMatchTheChart(t *testing.T) {
	t.Parallel()
	scripts := map[string]string{"s3-snapshot": s3SnapshotPy}
	for _, p := range engineProducers {
		scripts[p.kind] = *p.script
	}
	for name, script := range scripts {
		chart, err := os.ReadFile(filepath.Join("..", "..", "..", "operator", "helm-charts", "kusoaddon", "files", name+".py"))
		if err != nil {
			t.Fatal(err)
		}
		if string(chart) != script {
			t.Errorf("%s.py differs between the chart and server-go/internal/backup/scripts: copy one over the other", name)
		}
	}
}
