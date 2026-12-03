package kusoCli

import "testing"

// A command left out of the taxonomy lands in an "Additional Commands"
// bucket at the bottom of `kuso --help`, where nobody looks.
func TestEveryTopLevelCommandHasAHelpGroup(t *testing.T) {
	registerCommandGroups(rootCmd)
	for _, c := range rootCmd.Commands() {
		if c.Hidden || c.Name() == "help" || c.Name() == "completion" {
			continue
		}
		if c.GroupID == "" {
			t.Errorf("kuso %s has no help group: add it in groups.go", c.Name())
		}
	}
}
