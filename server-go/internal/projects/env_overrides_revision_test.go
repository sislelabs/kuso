package projects

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

func TestPatchEnvOverrides_RecordsARevisionThatUndoes(t *testing.T) {
	t.Parallel()
	s := overridesFixture(t, kube.KusoEnvironmentSpec{})
	ctx := context.Background()
	type rev struct {
		kind, name, summary string
		snap                []byte
	}
	var revs []rev
	s.RecordRevision = func(_ context.Context, _, kind, name, summary string, snap []byte) {
		revs = append(revs, rev{kind, name, summary, snap})
	}
	staging := func() *kube.KusoEnvironment {
		t.Helper()
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-staging")
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	unset := []string{"FOO"}
	if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{
		Set: map[string]json.RawMessage{"port": json.RawMessage("9999"), "stopped": json.RawMessage("true")}, VarsUnset: &unset}); err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 || revs[0].kind != "environment" || revs[0].name != "web-staging" {
		t.Fatalf("revisions = %+v, want one for environment web-staging", revs)
	}
	if want := "env staging overrides: set port, stopped; 1 unset variables"; revs[0].summary != want {
		t.Errorf("summary = %q, want %q", revs[0].summary, want)
	}
	// The same request again changes nothing and records nothing.
	if _, err := s.PatchEnvOverrides(ctx, "alpha", "web", "staging", PatchEnvOverridesRequest{Pin: []string{OverridePort}}); err != nil {
		t.Fatal(err)
	}
	if len(revs) != 1 {
		t.Fatalf("a no-op recorded a revision: %+v", revs[1:])
	}
	undo, ok := UndoSnapshot(revs[0].snap)
	if !ok {
		t.Fatal("the revision stores no earlier state")
	}
	if err := s.RevertEnvironmentSnapshot(ctx, "alpha", "web-staging", undo); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if e := staging(); e.Spec.Overrides != nil || e.Spec.Port != 8080 || e.Spec.Stopped {
		t.Errorf("after undo: overrides=%+v port=%d stopped=%v, want none, the service's 8080, false", e.Spec.Overrides, e.Spec.Port, e.Spec.Stopped)
	}
	if err := s.RevertEnvironmentSnapshot(ctx, "alpha", "web-staging", revs[0].snap); err != nil {
		t.Fatalf("revert to the change: %v", err)
	}
	if e := staging(); e.Spec.Port != 9999 || !e.Spec.Stopped || !slices.Equal(e.Spec.Overrides.VarsUnset, unset) {
		t.Errorf("after revert: port=%d stopped=%v overrides=%+v", e.Spec.Port, e.Spec.Stopped, e.Spec.Overrides)
	}
}
