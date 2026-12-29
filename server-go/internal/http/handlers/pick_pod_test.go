package handlers

import (
	"testing"

	"kuso/server/internal/projects"
)

// During a rollout the old ReplicaSet's pod still reports Ready while it
// drains; exec/shell/cp on it showed the value from before `env set --wait`.
func TestPickPodPrefersTheCurrentReplicaSet(t *testing.T) {
	t.Parallel()
	pods := []projects.PodSummary{
		{Name: "old", Ready: true, Current: false},
		{Name: "new-starting", Ready: false, Current: true},
		{Name: "new", Ready: true, Current: true},
	}
	if got := pickPod(pods, ""); got == nil || got.Name != "new" {
		t.Fatalf("picked %+v, want the ready pod of the current ReplicaSet", got)
	}
	if got := pickPod(pods[:2], ""); got == nil || got.Name != "old" {
		t.Fatalf("picked %+v, want a ready pod while no current one is ready", got)
	}
	if got := pickPod(pods, "old"); got == nil || got.Name != "old" {
		t.Fatalf("picked %+v, want the named pod", got)
	}
}
