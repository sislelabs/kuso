package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestValue(t *testing.T) {
	const in = `{
		"userId": "mallory", "role": "owner", "replicas": 3, "force": true,
		"password": "hunter2", "tlsSecret": "", "path": "/api/projects/shop/services/web2/env/variables",
		"command": ["sh", "-c", "PGPASSWORD=hunter2 psql -c 'drop table users'"],
		"envVars": [{"name": "LOG_LEVEL", "value": "debug"}, {"name": "API_TOKEN", "value": "hunter2"}, {"name": "STRIPE", "value": "sk_live_hunter2"}],
		"url": "https://hooks.example.com/run?token=hunter2&x=1",
		"key": "A_VERY_LONG_VARIABLE_NAME_2", "service": "shop-storefront-preview-pr-12-web"
	}`
	var v any
	if err := json.Unmarshal([]byte(in), &v); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(Value(v, false))
	got := string(b)
	if strings.Contains(got, "hunter2") {
		t.Errorf("a credential survived: %s", got)
	}
	for _, want := range []string{"mallory", "owner", "drop table users", "debug", "web2/env", "A_VERY_LONG_VARIABLE_NAME_2", "pr-12-web", `"tlsSecret":""`, `"force":true`, "x=1"} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is missing: %s", want, got)
		}
	}
	b, _ = json.Marshal(Value(map[string]any{"key": "COLOR", "value": "hunter2"}, true))
	if strings.Contains(string(b), "hunter2") {
		t.Errorf("allValues left the value: %s", b)
	}
}
