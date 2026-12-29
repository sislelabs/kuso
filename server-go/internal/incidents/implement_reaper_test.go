package incidents

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// An incident whose implement agent died without opening a PR stayed in
// "implementing" forever, holding a MaxConcurrent slot.
func TestReapStuckImplementing(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	in := db.Incident{
		ID: "inc-impl", EventType: "pod.crashed", Project: "p", Service: "web",
		TargetKey: "pod.crashed|p|web", State: db.IncidentImplementing, Title: "web crashed",
		Severity: "error", ContextPack: json.RawMessage(`{}`), AgentToken: "tok",
	}
	if err := d.CreateIncident(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := d.SetIncidentJob(ctx, in.ID, "implement", "kuso-incident-inc-impl-implement"); err != nil {
		t.Fatal(err)
	}
	// The Job is gone (TTL'd after it finished) and the incident never moved.
	m := &Manager{DB: d, Kube: &kube.Client{Clientset: fake.NewSimpleClientset()}, now: func() time.Time { return time.Now() }}
	m.reapStuckImplementing(ctx)
	got, err := d.GetIncident(ctx, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != db.IncidentTimedOut {
		t.Fatalf("state = %q, want %q", got.State, db.IncidentTimedOut)
	}
}
