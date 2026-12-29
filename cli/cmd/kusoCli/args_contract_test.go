package kusoCli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// resetParsedFlags undoes what earlier runRoot calls parsed, and what a test
// assigned: flags and their variables are package globals, so a run would
// otherwise see the last one's.
func resetParsedFlags(c *cobra.Command) {
	reset := func(f *pflag.Flag) {
		if !f.Changed && f.Value.String() == f.DefValue {
			return
		}
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			var def []string
			if d := strings.Trim(f.DefValue, "[]"); d != "" {
				def = strings.Split(d, ",")
			}
			_ = sv.Replace(def)
		} else {
			_ = f.Value.Set(f.DefValue)
		}
		f.Changed = false
	}
	c.Flags().VisitAll(reset)
	c.PersistentFlags().VisitAll(reset)
	for _, s := range c.Commands() {
		resetParsedFlags(s)
	}
}

// runRoot executes the real command tree with args and reports the error.
// Stdout/stderr are captured so help text doesn't pollute test output.
func runRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	enforceArgContracts(rootCmd)
	resetParsedFlags(rootCmd)
	var buf bytes.Buffer
	rootCmd.SetOut(&buf)
	rootCmd.SetErr(&buf)
	rootCmd.SetArgs(args)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		rootCmd.SetArgs(nil)
		resetParsedFlags(rootCmd)
	})
	_, err := rootCmd.ExecuteC()
	return buf.String(), err
}

func TestUnknownSubcommandUnderGroupErrors(t *testing.T) {
	for _, args := range [][]string{
		{"get", "bogusxyz"},
		{"project", "bogusxyz"},
		{"node", "bogusxyz"},
	} {
		_, err := runRoot(t, args...)
		if err == nil {
			t.Errorf("kuso %s: want error, got exit 0", strings.Join(args, " "))
			continue
		}
		if !strings.Contains(err.Error(), "bogusxyz") {
			t.Errorf("kuso %s: error should name the bad token, got %q", strings.Join(args, " "), err)
		}
	}
}

// Every runnable command must declare how many positionals it takes;
// cobra's default for a subcommand is "accept anything", which is how
// `kuso backup bogusxyz` started a real control-plane dump.
func TestEveryRunnableCommandDeclaresArgs(t *testing.T) {
	// cobra's built-in `help` takes a command path as positionals.
	enforceArgContracts(rootCmd)
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if c.Runnable() && c.Args == nil && c != rootCmd && c.Name() != "help" {
			t.Errorf("%s: runnable with no Args validator", c.CommandPath())
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
}

func TestLeafRejectsStrayPositional(t *testing.T) {
	for _, args := range [][]string{
		{"backup", "bogusxyz"},
		{"node", "cleanup", "server2"},
		{"status", "a", "b"},
	} {
		_, err := runRoot(t, args...)
		if err == nil || !(strings.Contains(err.Error(), "unknown command") || strings.Contains(err.Error(), "accepts at most")) {
			t.Errorf("kuso %s: want an args-validation error, got %v", strings.Join(args, " "), err)
		}
	}
}

func TestCronDeleteArgsSayWhatIsWrong(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"p", "", "ping"}, "<service> is empty"},
		{[]string{"p", "ping"}, "kuso cron delete-project p ping"},
	} {
		_, err := runRoot(t, append([]string{"cron", "delete", "--yes"}, c.args...)...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("kuso cron delete %q: want %q, got %v", c.args, c.want, err)
		}
	}
}

func TestWrongArgCountPrintsUseLine(t *testing.T) {
	_, err := runRoot(t, "project", "addon", "add", "only-one")
	if err == nil {
		t.Fatal("want arg-count error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "accepts 2 arg(s), received 1") {
		t.Errorf("want cobra's count message kept, got %q", msg)
	}
	if strings.Count(msg, "Usage: kuso project addon add <project> <name>") != 1 {
		t.Errorf("want the use line exactly once, got %q", msg)
	}
}

func TestBareGroupStillPrintsHelp(t *testing.T) {
	out, err := runRoot(t, "get")
	if err != nil {
		t.Fatalf("bare `kuso get` must keep exiting 0, got %v", err)
	}
	if !strings.Contains(out, "Available Commands") {
		t.Errorf("bare `kuso get` should print help, got:\n%s", out)
	}
}
