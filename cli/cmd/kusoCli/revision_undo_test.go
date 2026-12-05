package kusoCli

import (
	"encoding/json"
	"strings"
	"testing"
)

func rev(id, at, snapshot string) revisionRow {
	return revisionRow{ID: id, CreatedAt: at, Snapshot: json.RawMessage(snapshot)}
}

func TestPlanUndoReplaysSameFieldRevision(t *testing.T) {
	revs := []revisionRow{
		rev("old-port", "2026-11-09T09:30:00Z", `{"patch":{"port":3000}}`),
		rev("old-hc", "2026-11-09T09:00:00Z", `{"patch":{"healthcheck":{"path":"/"}}}`),
		rev("secret", "2026-11-09T10:30:00Z", `{"op":"env.secret","informational":true,"keys":["A"]}`),
		rev("bad-hc", "2026-11-09T10:00:00Z", `{"patch":{"healthcheck":{"path":"/nope"}}}`),
	}
	plan, err := planUndo(revs)
	if err != nil {
		t.Fatal(err)
	}
	if plan.change.ID != "bad-hc" || plan.target == nil || plan.target.ID != "old-hc" {
		t.Fatalf("change=%s target=%v; want bad-hc → old-hc", plan.change.ID, plan.target)
	}
}

func TestPlanUndoFallsBackToDefault(t *testing.T) {
	revs := []revisionRow{
		rev("first-hc", "2026-11-09T10:00:00Z", `{"patch":{"healthcheck":{"path":"/nope"}}}`),
		rev("port", "2026-11-09T09:00:00Z", `{"patch":{"port":3000}}`),
	}
	plan, err := planUndo(revs)
	if err != nil {
		t.Fatal(err)
	}
	if plan.target != nil || plan.defaultPatch == nil || plan.defaultPatch.Healthcheck == nil || plan.defaultPatch.Healthcheck.Path != "" {
		t.Fatalf("want a default healthcheck patch, got %+v", plan)
	}
	body, _ := json.Marshal(plan.defaultPatch)
	if string(body) != `{"healthcheck":{"path":""}}` {
		t.Errorf("patch body %s", body)
	}
}

func TestPlanUndoRefusesFieldWithoutDefault(t *testing.T) {
	_, err := planUndo([]revisionRow{rev("p", "2026-11-09T10:00:00Z", `{"patch":{"port":3000}}`)})
	if err == nil || !strings.Contains(err.Error(), "no default") {
		t.Fatalf("got %v", err)
	}
}

// The first change of a field without a default is undoable.
func TestPlanUndoUsesTheStoredEarlierValues(t *testing.T) {
	for name, snap := range map[string]string{
		"port":   `{"patch":{"port":9000},"before":{"port":8080}}`,
		"addons": `{"op":"service.subscribedAddons","subscribedAddons":["db"],"before":{"op":"service.subscribedAddons","subscribedAddons":[]}}`,
	} {
		plan, err := planUndo([]revisionRow{rev("p", "2026-11-09T10:00:00Z", snap)})
		if err != nil || !plan.exact {
			t.Errorf("%s: plan=%+v err=%v", name, plan, err)
		}
	}
}

func TestRevisionChangedText(t *testing.T) {
	r := rev("x", "2026-11-09T10:00:00Z", `{"patch":{"healthcheck":{},"port":1},"revertOf":"5144e1f1-591a-4fd4"}`)
	if got := revisionChangedText(r); got != "healthcheck, port (revert of 5144e1f1)" {
		t.Errorf("got %q", got)
	}
	s := revisionRow{Snapshot: json.RawMessage(`{"op":"env.secret","informational":true}`), ChangedKeys: []string{"A", "B"}}
	if got := revisionChangedText(s); got != "env A, B" {
		t.Errorf("secret write: got %q", got)
	}
}

// H1: a secret write was skipped as "not replayable", so undo replayed an
// older, possibly broken, variable list instead of undoing it.
func TestPlanUndoUndoesTheNewestVariableChange(t *testing.T) {
	secret := rev("secret", "2026-11-30T10:30:00Z", `{"op":"service.envSecret","informational":true,"keys":["FOO"],"undo":"u"}`)
	secret.ChangedKeys = []string{"FOO"}
	older := []revisionRow{
		rev("fix", "2026-11-30T10:00:00Z", `{"op":"service.envVars","envVars":[]}`),
		rev("broken", "2026-11-30T09:00:00Z", `{"op":"service.envVars","envVars":[{"name":"REF"}]}`),
	}
	secret.Undoable = true
	plan, err := planUndo(append([]revisionRow{secret}, older...))
	if err != nil || !plan.undoVars || plan.change.ID != "secret" || plan.target != nil {
		t.Fatalf("plan=%+v err=%v; want an undo of the secret write", plan, err)
	}
	secret.Undoable = false
	if _, err := planUndo(append([]revisionRow{secret}, older...)); err == nil || !strings.Contains(err.Error(), "FOO") {
		t.Fatalf("err=%v; want a refusal naming FOO", err)
	}
}

// An env's newer image or domain change doesn't hide its variable change.
func TestPlanEnvUndoTakesNewestVariableChange(t *testing.T) {
	vars := rev("vars", "2026-11-09T10:00:00Z", `{"op":"environment.overrides","service":"web","env":"staging","undo":"u1"}`)
	vars.Undoable = true
	revs := []revisionRow{
		rev("older", "2026-11-09T09:00:00Z", `{"op":"environment.overrides","service":"web","env":"staging","undo":"u0"}`),
		vars,
		rev("image", "2026-11-09T11:00:00Z", `{"op":"environment.image"}`),
	}
	plan, err := planEnvUndo(revs, "staging")
	if err != nil || plan.change.ID != "vars" || !plan.undoVars {
		t.Fatalf("plan = %+v, %v; want an undo of vars", plan, err)
	}
	if _, err := planEnvUndo(revs[2:], "staging"); err == nil || !strings.Contains(err.Error(), "no variable change on staging") {
		t.Errorf("only an image change: %v", err)
	}
	vars.Undoable = false
	if _, err := planEnvUndo([]revisionRow{vars}, "staging"); err == nil || !strings.Contains(err.Error(), "no longer has its earlier values") {
		t.Errorf("unstored change: %v", err)
	}
}

func TestUndoReportNamesEnvStepAsShown(t *testing.T) {
	out := captureStdout(t, func() {
		printUndoReport(undoReportRow{DryRun: true, Steps: []undoStepRow{{Status: "planned", Kind: "environment", Project: "shop", Name: "box-staging-production", Shown: "box/staging", Summary: "env staging: env set X"}}})
	})
	if !strings.Contains(out, "environment shop/box/staging: env staging: env set X") || strings.Contains(out, "production") {
		t.Errorf("report:\n%s", out)
	}
}

// r9h A9H-1: the plan names what a variable step does to each key, so a
// generated secret the undo removes doesn't read as left alone.
func TestUndoReportNamesEachVariable(t *testing.T) {
	out := captureStdout(t, func() {
		printUndoReport(undoReportRow{DryRun: true, Steps: []undoStepRow{{Status: "planned", Kind: "service", Project: "shop", Name: "web",
			Summary: "2 variable changes, from secret generate JWT_SECRET",
			Changes: []varUndoChange{{Name: "JWT_SECRET", Action: "remove"}, {Name: "API_KEY", Action: "change"}}}}})
	})
	for _, want := range []string{"removes JWT_SECRET (added in this session)", "puts API_KEY back to its earlier value"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// Undoing an undo puts the bad change back; the plan must say so.
func TestUndoOfAnUndoSaysItReapplies(t *testing.T) {
	revs := []revisionRow{
		rev("bad-cmd-id-long", "2026-11-09T10:00:00Z", `{"patch":{"command":["sh","-c","exit 1"]},"before":{"command":[]}}`),
		rev("fix", "2026-11-09T10:01:00Z", `{"patch":{"command":[]},"before":{"command":["sh","-c","exit 1"]},"revertOf":"bad-cmd-id-long"}`),
	}
	plan, err := planUndo(revs)
	if err != nil {
		t.Fatal(err)
	}
	plan.reapplies = revertedChange(plan.change, revs)
	if got := plan.describe(); !strings.Contains(got, "it was itself an undo of the command change from") || !strings.Contains(got, "RE-APPLIES") {
		t.Errorf("describe = %q", got)
	}
	if got := revertedChange(rev("r", "2026-11-09T10:01:00Z", `{"patch":{"port":1},"revertOf":"0123456789ab"}`), nil); got != "revision 01234567" {
		t.Errorf("unlisted revert target = %q", got)
	}
	if got := revertedChange(revs[0], revs); got != "" {
		t.Errorf("a direct edit reapplies nothing, got %q", got)
	}
}
