package kusoCli

import (
	"strings"
	"testing"
	"time"
)

// 3 GiB in use but 7.45 of 7.65 GiB requested: the new pod doesn't fit.
const requestedNode = `[{"name":"rv","ready":true,"schedulable":true,"memCapacityBytes":8268218368,"memUsageBytes":3221225472,"memAllocatableBytes":8217890816,"memRequestedBytes":7998537728}]`

func TestNodeListShowsRequestedMemory(t *testing.T) {
	scriptedServer(t, []scriptedResp{{200, requestedNode}})
	out, err := grabStdout(func() error { _, err := runRoot(t, "node", "list"); return err })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "7.4Gi / 7.7Gi (97%)") {
		t.Errorf("no requested memory in:\n%s", out)
	}
}

func TestCapacityShowsRequestedMemory(t *testing.T) {
	scriptedServer(t, []scriptedResp{
		{200, `{"nodes":[{"node":"rv","memory":{"used":3221225472,"capacity":8268218368,"enough":true}}]}`},
		{200, requestedNode},
	})
	out, err := grabStdout(func() error { _, err := runRoot(t, "capacity"); return err })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "server rv memory requested") || !strings.Contains(out, "97%") || !strings.Contains(out, "new pods can request 209.2Mi") {
		t.Errorf("no requested memory in:\n%s", out)
	}
}

func TestRolloutUnschedulablePointsAtNodeList(t *testing.T) {
	scriptedServer(t, []scriptedResp{{200, `[]`}})
	status := map[string]any{
		"state": "stuck",
		"stuck": map[string]any{"reason": "unschedulable", "message": "0/1 nodes are available: 1 Insufficient memory."},
	}
	err := rolloutFailure("p", "web", "staging", "dockerfile", status, time.Now())
	shown := plainError(err.Error(), "p", "web --env staging")
	if !strings.Contains(shown, "look:      kuso node list") || !strings.Contains(shown, "kuso service set p web --env staging --size") {
		t.Errorf("got:\n%s", shown)
	}
	if strings.Contains(shown, "service crash") || strings.Contains(shown, "kuso usage") || strings.Count(shown, "kuso node list") != 1 {
		t.Errorf("got:\n%s", shown)
	}
}
