package kusoCli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMCPConfig(t *testing.T) {
	for client, want := range map[string]string{
		"claude": "claude mcp add --transport http kuso 'https://k.example/mcp?readonly=1' --header \"Authorization: Bearer $KUSO_MCP_TOKEN\"\n",
		"json":   `"url": "https://k.example/mcp?readonly=1"`,
		"cursor": `"Authorization": "Bearer ${env:KUSO_MCP_TOKEN}"`,
		"":       "kuso token create --name mcp --access read",
	} {
		got, err := mcpConfigText(client, "https://k.example", true)
		if err != nil || !strings.Contains(got, want) {
			t.Errorf("%q: %v\n%s", client, err, got)
		}
		if (client == "json" || client == "cursor") && !json.Valid([]byte(got)) {
			t.Errorf("%s is not JSON:\n%s", client, got)
		}
	}
	if _, err := mcpConfigText("vim", "x", false); err == nil {
		t.Error("unknown client accepted")
	}
}

func TestProbeMCP(t *testing.T) {
	code := 401
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the probe sent a credential")
		}
		w.WriteHeader(code)
	}))
	defer srv.Close()
	if w := probeMCP(srv.URL); w != "" {
		t.Error(w)
	}
	code = 404
	if w := probeMCP(srv.URL); !strings.Contains(w, "404") {
		t.Errorf("%q", w)
	}
}
