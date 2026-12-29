package handlers

import (
	"encoding/json"
	"reflect"
	"testing"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"
)

// Whatever a client may send has to reach the internal request: hostUsers
// was dropped here, so a service asked to run in a user namespace did not.
func TestApiv1CreateServiceToDomain_CarriesEveryField(t *testing.T) {
	t.Parallel()
	var in apiv1.CreateServiceRequest
	fillWire(reflect.ValueOf(&in).Elem())
	asMap := func(v any) map[string]any {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]any{}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want, got := asMap(in), asMap(apiv1CreateServiceToDomain(in))
	delete(want, "skipFirstBuild") // read by the handler, not stored
	for name, w := range want {
		if !reflect.DeepEqual(got[name], w) {
			t.Errorf("%s = %v, want %v", name, got[name], w)
		}
	}
}
