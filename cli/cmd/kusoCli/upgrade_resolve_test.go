package kusoCli

import "testing"

// --keep-mine=false counts as a flag that was given, and the answer fell
// through to "retry".
func TestUpgradeResolveNeedsOneTrueFlag(t *testing.T) {
	if got, err := upgradeResolveAnswer(false, false, false); err == nil {
		t.Errorf("no flag true: sent %q", got)
	}
	for want, f := range map[string][3]bool{"keep-mine": {true}, "take-release": {false, true}, "retry": {false, false, true}} {
		if got, err := upgradeResolveAnswer(f[0], f[1], f[2]); err != nil || got != want {
			t.Errorf("%s: got %q, %v", want, got, err)
		}
	}
}
