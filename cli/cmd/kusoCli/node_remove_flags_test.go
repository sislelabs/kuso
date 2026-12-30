package kusoCli

import (
	"strings"
	"testing"
)

// `node remove w2 --user root --ssh-key-file k` without --host removed the
// node from the cluster and never touched the machine, without a word.
func TestNodeRemoveRefusesSSHFlagsWithoutAHost(t *testing.T) {
	if err := nodeRemoveCmd.Flags().Set("user", "root"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = nodeRemoveCmd.Flags().Set("user", "")
		nodeRemoveCmd.Flags().Lookup("user").Changed = false
	})
	err := nodeRemoveCmd.RunE(nodeRemoveCmd, []string{"w2"})
	if err == nil || !strings.Contains(err.Error(), "--user needs --host") {
		t.Errorf("got %v", err)
	}
}
