package kusoCli

import (
	"encoding/json"
	"strings"
	"testing"
)

// An argument mistake is code "usage" and exit 2, so a script tells "fix
// your command line" from "the server said no" (exit 1) without the prose.
func TestUsageErrorsAreCodedAndExitTwo(t *testing.T) {
	for _, args := range [][]string{
		{"run", "cancel"},              // too few arguments
		{"run", "cancel", "--bogus-x"}, // unknown flag
		{"project", "bogusxyz"},        // unknown subcommand
		{"bogusxyz"},                   // unknown command
		{"promote", "p", "s"},          // a required flag left out
	} {
		_, err := runRoot(t, args...)
		if err == nil {
			t.Errorf("%v: want an error", args)
			continue
		}
		err = classifyUsage(err)
		if got := exitCodeOf(err); got != 2 {
			t.Errorf("%v: exit %d, want 2 (%v)", args, got, err)
		}
		var b strings.Builder
		writeJSONError(&b, "kuso", err)
		var out commandError
		if json.Unmarshal([]byte(b.String()), &out) != nil || out.Code != "usage" {
			t.Errorf("%v: %s", args, b.String())
		}
	}
	scriptedServer(t, []scriptedResp{{409, `{"error":"exists","code":"conflict"}`}})
	if _, err := runRoot(t, "run", "cancel", "p", "r1"); exitCodeOf(classifyUsage(err)) != 1 {
		t.Errorf("a server refusal must stay exit 1: %v", err)
	}
}
