package tools

import (
	"strings"
	"testing"
)

func TestListPreviews_ShowsBranchEnvFenced(t *testing.T) {
	sess, reqs := fullSession(t, true, reply(`[{"name":"preview-br-agent-x","kind":"branch","branch":"agent/x",
		"services":[{"service":"web","env":"shop-web-br-agent-x","url":"https://web-agent-x.example.com"}],
		"reclaimAt":"2026-12-09T12:00:00Z"}]`))
	text, isErr, err := callText(t, sess, "list_previews", map[string]any{"project": "shop"})
	if err != nil || isErr {
		t.Fatalf("%v %v %s", err, isErr, text)
	}
	for _, want := range []string{"preview-br-agent-x (branch agent/x)", "web https://web-agent-x.example.com", "removed if no push by 2026-12-09T12:00:00Z", untrustedOpen} {
		if !strings.Contains(text, want) {
			t.Errorf("lacks %q:\n%s", want, text)
		}
	}
	if r := reqs(); len(r) != 1 || r[0].Path != "/api/projects/shop/previews" {
		t.Errorf("requests = %+v", r)
	}
}

func TestUpdateProject_BranchEnvsAndReclaim(t *testing.T) {
	sess, reqs := fullSession(t, false, reply(`{}`))
	_, isErr, err := callText(t, sess, "update_project", map[string]any{
		"name": "shop", "branch_envs": "agent/*", "branch_envs_ttl": "48h", "previews_reclaim_days": 0, "confirm": true,
	})
	if err != nil || isErr {
		t.Fatalf("%v %v", err, isErr)
	}
	r := reqs()
	if len(r) != 1 || r[0].Body != `{"previews":{"branchEnvs":{"pattern":"agent/*","ttl":"48h"},"reclaimAfterDays":0}}` {
		t.Errorf("requests = %+v", r)
	}
	if _, isErr, _ := callText(t, sess, "update_project", map[string]any{"name": "shop", "branch_envs": "OFF", "confirm": true}); isErr {
		t.Fatal("off refused")
	}
	if r := reqs(); len(r) != 2 || !strings.Contains(r[1].Body, `"pattern":""`) {
		t.Errorf("off sent %+v", r)
	}
}
