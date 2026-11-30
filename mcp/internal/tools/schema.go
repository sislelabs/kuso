package tools

import (
	"reflect"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
)

// inputSchemas caches inferred schemas: the hosted endpoint registers every
// tool again for each request.
var inputSchemas sync.Map // reflect.Type -> *jsonschema.Schema

// inputSchema is the schema of In with the `enum:"a,b"` tags applied, which
// the SDK's own inference doesn't read.
func inputSchema[In any]() (*jsonschema.Schema, error) {
	t := reflect.TypeFor[In]()
	if s, ok := inputSchemas.Load(t); ok {
		return s.(*jsonschema.Schema), nil
	}
	s, err := jsonschema.For[In](&jsonschema.ForOptions{})
	if err != nil {
		return nil, err
	}
	for i := range t.NumField() {
		f := t.Field(i)
		values := f.Tag.Get("enum")
		if values == "" {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		for _, v := range strings.Split(values, ",") {
			s.Properties[name].Enum = append(s.Properties[name].Enum, v)
		}
	}
	inputSchemas.Store(t, s)
	return s, nil
}
