package handlers

import "testing"

// AG-M2: db sql blamed the browser role when the database pod was down.
func TestDatabaseDown(t *testing.T) {
	t.Parallel()
	down := map[string]any{"stateDetail": "Node rv-1 is low on disk", "pods": map[string]any{"ready": 0, "total": 1}}
	if got := databaseDown(down); got != "Node rv-1 is low on disk" {
		t.Errorf("got %q", got)
	}
	for _, st := range []map[string]any{nil, {"stateDetail": "x"}, {"stateDetail": "x", "pods": map[string]any{"ready": 1, "total": 2}}} {
		if got := databaseDown(st); got != "" {
			t.Errorf("databaseDown(%v) = %q, want empty", st, got)
		}
	}
}
