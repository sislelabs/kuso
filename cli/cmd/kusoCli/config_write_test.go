package kusoCli

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestReplacePrivateFile_ManyWritersAtOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "kuso.yaml")
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := replacePrivateFile(path, []byte("a: 1\n")); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, want 0600", st.Mode().Perm())
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp")); len(left) > 0 {
		t.Errorf("temp files stay: %v", left)
	}
}
