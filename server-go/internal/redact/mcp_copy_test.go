package redact

import (
	"os"
	"regexp"
	"slices"
	"testing"

	mcpredact "github.com/sislelabs/kuso/mcp/redact"
)

// kuso-mcp carries a copy of command.go for its approval prompts.
func TestMCPCopyMatches(t *testing.T) {
	header := regexp.MustCompile(`(?s)^.*?\nimport \(`)
	var files [2][]byte
	for i, p := range []string{"command.go", "../../../mcp/redact/command.go"} {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		files[i] = header.ReplaceAll(b, nil)
	}
	if string(files[0]) != string(files[1]) {
		t.Error("mcp/redact/command.go differs from command.go; copy it over")
	}
	for _, c := range argvCases {
		if got, want := mcpredact.Argv(c.in), Argv(c.in); !slices.Equal(got, want) {
			t.Errorf("%q: mcp %q, server %q", c.in, got, want)
		}
	}
}
