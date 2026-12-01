package projects

import (
	"reflect"
	"slices"
	"testing"
)

func TestConfinedPatchFieldsClassified(t *testing.T) {
	t.Parallel()
	rt := reflect.TypeOf(PatchServiceRequest{})
	for i := range rt.NumField() {
		if _, ok := confinedPatchFields[rt.Field(i).Name]; !ok {
			t.Errorf("PatchServiceRequest.%s isn't classified in confinedPatchFields", rt.Field(i).Name)
		}
	}
	port, internal := int32(80), true
	if got := ConfinedPatchRefused(PatchServiceRequest{Port: &port}); len(got) != 0 {
		t.Errorf("port refused: %v", got)
	}
	if got := ConfinedPatchRefused(PatchServiceRequest{Port: &port, Internal: &internal, Domains: &[]ServiceDomain{}}); !slices.Equal(got, []string{"domains", "internal"}) {
		t.Errorf("refused %v", got)
	}
}
