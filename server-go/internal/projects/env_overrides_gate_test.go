package projects

import (
	"slices"
	"testing"
)

// Every field the overrides route sets must map onto a service PATCH field
// the confined rule knows, or ConfinedOverrideRefused lets it through.
func TestOverridePatchFieldCoversSettable(t *testing.T) {
	t.Parallel()
	for name := range settableOverrideFields {
		pf, ok := overridePatchField[name]
		if !ok {
			t.Errorf("%s has no PatchServiceRequest field", name)
			continue
		}
		if _, ok := confinedPatchFields[pf]; !ok {
			t.Errorf("%s maps to %s, which confinedPatchFields doesn't list", name, pf)
		}
	}
}

// Every field of an override group needs a service PATCH field (or "" for
// none), or a pin of its group passes the confined rule unchecked.
func TestOverrideGroupFieldsHaveAPatchField(t *testing.T) {
	t.Parallel()
	for name, class := range envSpecFieldClass {
		if !IsOverrideFieldGroup(class) {
			continue
		}
		_, settable := overridePatchField[name]
		_, pinOnly := unsettablePatchField[name]
		if settable == pinOnly {
			t.Errorf("%s (group %s) must be in exactly one of overridePatchField and unsettablePatchField", name, class)
		}
	}
}

func TestConfinedOverrideRefused_PinIsHeldToTheSetRule(t *testing.T) {
	t.Parallel()
	closed := []string{OverrideEgress, OverrideInternal, OverridePlacement, OverrideSecurityContext, OverrideStopped, OverrideSubscriptions, OverrideVolumes}
	if got := ConfinedOverrideRefused(PatchEnvOverridesRequest{Pin: slices.Concat(closed, []string{OverridePort, OverrideScale, OverrideCommand})}); !slices.Equal(got, closed) {
		t.Errorf("refused pins = %v, want %v", got, closed)
	}
}
