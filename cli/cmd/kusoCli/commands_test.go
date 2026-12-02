package kusoCli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The skill's command index is generated from the command tree, so a new
// command can't be missing from it. KUSO_UPDATE_COMMANDS=1 rewrites it.
func TestCommandIndexIsCurrent(t *testing.T) {
	enforceArgContracts(rootCmd)
	path := filepath.Join(skillDir, "references", "commands.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	begin, end := strings.Index(doc, commandIndexBegin), strings.Index(doc, commandIndexEnd)
	if begin < 0 || end < begin {
		t.Fatalf("%s has no generated command index", path)
	}
	var want bytes.Buffer
	writeCommandIndex(&want, rootCmd, true)
	got := doc[begin : end+len(commandIndexEnd)+1]
	if got == want.String() {
		return
	}
	if os.Getenv("KUSO_UPDATE_COMMANDS") == "1" {
		if err := os.WriteFile(path, []byte(doc[:begin]+want.String()+doc[end+len(commandIndexEnd)+1:]), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Errorf("%s is out of date with the commands; regenerate it with KUSO_UPDATE_COMMANDS=1 go test ./cmd/kusoCli -run TestCommandIndexIsCurrent", path)
}

func TestCommandIndexListsEveryCommand(t *testing.T) {
	enforceArgContracts(rootCmd)
	var b bytes.Buffer
	writeCommandIndex(&b, rootCmd, false)
	for _, want := range []string{"kuso build trigger <project> <service>", "kuso environment create <project> <name>", "kuso commands"} {
		if !strings.Contains(b.String(), want+" ") && !strings.Contains(b.String(), want+"\n") {
			t.Errorf("index lacks %q", want)
		}
	}
	if strings.Contains(b.String(), "kuso env-group") {
		t.Error("index lists the hidden env-group alias")
	}
}
