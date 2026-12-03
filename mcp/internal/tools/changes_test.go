package tools

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// propose sends the tool's request with ?propose=1 and answers with the
// server's change request, not with what the tool says about a change it
// made.
func TestChangeRequestPropose(t *testing.T) {
	sess, reqs := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.URL.Query().Get("propose") == "1" {
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"changeRequest":{"id":"c1"},"message":"now change request c1 for the admins of shop"}`))
			return
		}
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"production_admin_required","error":"forbidden"}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "change_requests", Arguments: map[string]any{
		"action": "propose", "tool": "manage_service", "reason": "night maintenance",
		"arguments": map[string]any{"project": "shop", "service": "web", "action": "stop", "confirm": true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(resultText(res), "change request c1") {
		t.Errorf("propose answered: %+v %s", res.IsError, resultText(res))
	}
	var sent bool
	for _, r := range reqs() {
		if r.Method == http.MethodPost && strings.Contains(r.Path, "/services/web/stop") && strings.Contains(r.Path, "propose=1") && strings.Contains(r.Path, "proposeReason=night+maintenance") {
			sent = true
		}
	}
	if !sent {
		t.Errorf("no proposed stop sent: %+v", reqs())
	}

	res, err = sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "change_requests", Arguments: map[string]any{"action": "propose", "tool": "status"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError {
		t.Errorf("propose ran a reading tool: %s", resultText(res))
	}
}

// show prints the query and body the approval replays.
func TestChangeRequestShowPrintsRequest(t *testing.T) {
	sess, _ := fullSession(t, false, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"changeRequest":{"id":"c1","method":"DELETE","path":"/api/projects/shop/addons/db","query":"confirm=db","body":"{\"x\":1}","status":"pending"}}`))
	})
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "change_requests", Arguments: map[string]any{"action": "show", "id": "c1"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultText(res); !strings.Contains(got, `DELETE /api/projects/shop/addons/db?confirm=db {"x":1}`) {
		t.Errorf("show: %s", got)
	}
}
