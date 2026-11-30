package kusoCli

import (
	"strings"
	"testing"

	"kuso/pkg/kusoApi"
)

// AG-M2: a database that can't run read as a plain "db (postgres 16)", and
// a node evicting pods as "Ready".
func TestStatusNamesWhatIsDown(t *testing.T) {
	addons := []map[string]any{
		{"metadata": map[string]any{"name": "shop-db"}, "spec": map[string]any{"kind": "postgres", "version": "16"},
			"status": map[string]any{"state": "stuck", "stateDetail": "Node rv-1 is low on disk"}},
		{"metadata": map[string]any{"name": "shop-cache"}, "spec": map[string]any{"kind": "redis"},
			"status": map[string]any{"state": "live", "stateDetail": "1/1 pods ready"}},
	}
	got := addonsStatusLines("shop", addons)
	if want := "\naddons: cache (redis), db (postgres 16)\n  db is stuck: Node rv-1 is low on disk\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	n := kusoApi.NodeSummary{Ready: true, Schedulable: true, Conditions: []kusoApi.NodeCondition{
		{Type: "MemoryPressure", Status: "False"}, {Type: "DiskPressure", Status: "True"}}}
	if s := nodeStatus(n); !strings.Contains(s, "DiskPressure") || strings.Contains(s, "Memory") {
		t.Errorf("nodeStatus = %q", s)
	}
}
