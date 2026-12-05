package kusoCli

import (
	"testing"

	"github.com/spf13/cobra"
)

// Every rollout --wait waits out the deploy check, so each one also takes
// --no-verify to return once the change serves.
func TestEveryWaitTakesNoVerify(t *testing.T) {
	n := 0
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if f := c.Flags().Lookup("wait"); f != nil && f.Usage == rolloutWaitUsage {
			n++
			if c.Flags().Lookup("no-verify") == nil {
				t.Errorf("%s has --wait but no --no-verify", c.CommandPath())
			}
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(rootCmd)
	if n == 0 {
		t.Fatal("found no command with --wait")
	}
}
