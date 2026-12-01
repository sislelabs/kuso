package kusoCli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sislelabs/kuso/compose"
)

func TestFileContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.conf")
	if err := os.WriteFile(p, []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := fileContent(nil, p); err != nil || got != "a\n" {
		t.Errorf("the last newline belongs to the file: %q %v", got, err)
	}
	old := secretStdin
	t.Cleanup(func() { secretStdin = old })
	secretStdin = strings.NewReader("b\n")
	if got, err := fileContent([]string{"-"}, ""); err != nil || got != "b\n" {
		t.Errorf("stdin: %q %v", got, err)
	}
	for _, c := range []struct {
		rest []string
		file string
	}{{nil, ""}, {[]string{"text"}, ""}, {[]string{"-"}, p}} {
		if _, err := fileContent(c.rest, c.file); err == nil {
			t.Errorf("%v %q accepted", c.rest, c.file)
		}
	}
}

// A compose file from elsewhere must not read outside its own directory.
func TestComposeFileReader(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "app")
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(filepath.Join(dir, "conf.d"), 0o700),
		os.WriteFile(filepath.Join(dir, "nginx.conf"), []byte("ok"), 0o600),
		os.WriteFile(filepath.Join(root, "id_ed25519"), []byte("private"), 0o600),
		os.Symlink(filepath.Join(root, "id_ed25519"), filepath.Join(dir, "link.conf"))); err != nil {
		t.Fatal(err)
	}
	read := composeFileReader(dir)
	if got, err := read("./nginx.conf"); err != nil || got != "ok" {
		t.Errorf("%q %v", got, err)
	}
	if _, err := read("./conf.d"); !errors.Is(err, compose.ErrNotAFile) {
		t.Errorf("directory: %v", err)
	}
	for _, name := range []string{"../id_ed25519", "link.conf", "conf.d/../../id_ed25519", "missing.conf"} {
		if got, err := read(name); err == nil {
			t.Errorf("%s read %q", name, got)
		}
	}
}
