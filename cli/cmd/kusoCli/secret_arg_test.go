package kusoCli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretArgSources(t *testing.T) {
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	orig := secretStdin
	t.Cleanup(func() { secretStdin = orig })
	for _, tc := range []struct {
		name, file, stdin, want string
		args                    []string
		warns, fails            bool
	}{
		{name: "stdin", args: []string{"-"}, stdin: "from-stdin\n", want: "from-stdin"},
		{name: "file", file: file, want: "from-file"},
		{name: "literal", args: []string{"lit"}, want: "lit", warns: true},
		{name: "nothing", fails: true},
		{name: "empty stdin", args: []string{"-"}, stdin: "\n", fails: true},
		{name: "both", args: []string{"-"}, file: file, stdin: "x", fails: true},
	} {
		secretStdin = strings.NewReader(tc.stdin)
		var got string
		_, stderr, err := grabOutput(func() error {
			var err error
			got, err = secretArg("the DSN", tc.args, tc.file)
			return err
		})
		if got != tc.want || (err != nil) != tc.fails || strings.Contains(stderr, "warning") != tc.warns || strings.Contains(stderr, "lit\n") {
			t.Errorf("%s: %q, %v, stderr %q", tc.name, got, err, stderr)
		}
	}
}
