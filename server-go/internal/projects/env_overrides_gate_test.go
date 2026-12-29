package projects

import "testing"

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
