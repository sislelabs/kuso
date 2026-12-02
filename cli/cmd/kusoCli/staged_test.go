package kusoCli

import (
	"encoding/json"
	"testing"
)

func TestStagedRowSummary_FlagsSecretsToRetype(t *testing.T) {
	var r stagedRow
	if err := json.Unmarshal([]byte(`{"service":"web","data":{
		"env":{"set":[{"name":"LOG_LEVEL"},{"name":"API_TOKEN","lost":true}],"unset":[{"name":"OLD"}]},
		"settings":{"fields":{"port":"8080"},"lost":["repoToken"]}}}`), &r); err != nil {
		t.Fatal(err)
	}
	want := "set LOG_LEVEL, API_TOKEN (value needed); unset OLD; settings port, repoToken"
	if got := r.summary(); got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}
