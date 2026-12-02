package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A refusal reaches the agent with the server's code and status, in the text
// and as structuredContent, so it can act on the code instead of the prose.
func TestToolErrorsCarryTheCode(t *testing.T) {
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden: changing production needs the project admin role","code":"production_admin_required","requestId":"rid-1"}`))
	})
	for _, c := range []struct {
		tool       string
		args       map[string]any
		code       string
		status     float64
		textSubstr string
	}{
		{"set_env", map[string]any{"project": "shop", "service": "api", "envVars": []map[string]string{{"name": "A", "value": "b"}}, "confirm": true}, "production_admin_required", 403, "403 production_admin_required"},
		{"manage_service", map[string]any{"project": "shop", "service": "api", "action": "restart"}, "confirm_required", 0, "confirm=true"},
		{"diagnose", map[string]any{"project": "shop"}, "usage", 0, "required"},
	} {
		res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatal(err)
		}
		text := ""
		for _, x := range res.Content {
			text += x.(*mcp.TextContent).Text
		}
		if !res.IsError || !strings.Contains(text, c.textSubstr) {
			t.Errorf("%s: isError=%v text=%s", c.tool, res.IsError, text)
		}
		var sc struct {
			Code      string  `json:"code"`
			Status    float64 `json:"status"`
			RequestID string  `json:"requestId"`
		}
		raw, _ := json.Marshal(res.StructuredContent)
		_ = json.Unmarshal(raw, &sc)
		if sc.Code != c.code || sc.Status != c.status {
			t.Errorf("%s: structuredContent = %s, want code %s status %v", c.tool, raw, c.code, c.status)
		}
		if c.status != 0 && sc.RequestID != "rid-1" {
			t.Errorf("%s: requestId = %q", c.tool, sc.RequestID)
		}
	}
}

// Every code the instructions promise has advice on what to do.
func TestInstructionsExplainEveryCode(t *testing.T) {
	for _, code := range errorCodes {
		if !strings.Contains(Instructions, code) {
			t.Errorf("Instructions don't say how to act on %q", code)
		}
	}
}

// P5: set_env without confirm previews the write on the server, so the agent
// sees what it would change, or that it would be refused, before asking.
func TestSetEnvPreview(t *testing.T) {
	sess, reqs := fullSession(t, false, reply(`{"dryRun":true,"env":[{"name":"A","action":"change"},{"name":"OLD","action":"remove"}],"rollsOut":true}`))
	text, isErr, err := callText(t, sess, "set_env", map[string]any{"project": "shop", "service": "api", "envVars": []map[string]string{{"name": "A", "value": "b"}}, "unset": []string{"OLD"}})
	if err != nil || !isErr || !strings.Contains(text, "change A, remove OLD; every environment rolls out") {
		t.Errorf("%v %v %s", err, isErr, text)
	}
	for _, r := range reqs() {
		if !strings.HasSuffix(r.Path, "dryRun=true") {
			t.Errorf("a preview sent %s %s", r.Method, r.Path)
		}
	}
}
