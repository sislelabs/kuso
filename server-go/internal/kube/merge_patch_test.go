package kube

import (
	"encoding/json"
	"testing"
)

func TestCRPatchJSON(t *testing.T) {
	t.Parallel()
	const text = "\x1b[31mred\x1b[0m \a \U000E0067 \"quoted\"\n"
	body, err := CRPatch{ResourceVersion: "7", Annotations: map[string]any{"a/b": text, "gone": nil}, Spec: map[string]any{"done": true}}.JSON()
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Metadata struct {
			ResourceVersion string
			Annotations     map[string]*string
		}
		Spec map[string]any
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("%v in %s", err, body)
	}
	if v := got.Metadata.Annotations["a/b"]; v == nil || *v != text {
		t.Errorf("annotation = %v, want the text unchanged", v)
	}
	if v, ok := got.Metadata.Annotations["gone"]; !ok || v != nil {
		t.Errorf("a nil value must be sent as null: %s", body)
	}
	if got.Metadata.ResourceVersion != "7" || got.Spec["done"] != true {
		t.Errorf("patch = %s", body)
	}
}
