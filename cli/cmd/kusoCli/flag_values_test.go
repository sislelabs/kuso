package kusoCli

import (
	"strings"
	"testing"

	"github.com/spf13/pflag"
)

// L9: a string flag followed by another flag took it as its value.
func TestFlagValueThatIsAFlagRefused(t *testing.T) {
	for _, args := range [][]string{
		{"login", "--code", "--help"},
		{"backup", "settings", "set", "--bucket", "--help"},
		{"token", "create", "--name", "-h"},
	} {
		_, err := runRoot(t, args...)
		if err == nil || !strings.Contains(err.Error(), "which is a flag, not a value") {
			t.Errorf("%v: err = %v", args, err)
		}
	}
}

func TestFlagValueDashAllowed(t *testing.T) {
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	fs.StringArray("command", nil, "")
	fs.String("value", "", "")
	fs.StringSlice("label", nil, "")
	if err := fs.Parse([]string{"--command", "app", "--command", "--port", "--value", "-"}); err != nil {
		t.Fatal(err)
	}
	if err := checkFlagValues(fs); err != nil {
		t.Errorf("argv word refused: %v", err)
	}
	if err := fs.Parse([]string{"--label", "a=b", "--label", "--help"}); err != nil {
		t.Fatal(err)
	}
	if err := checkFlagValues(fs); err == nil {
		t.Error("--label --help accepted")
	}
}
