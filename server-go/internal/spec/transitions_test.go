package spec

import (
	"context"
	"strings"
	"testing"
)

// The live default window and a bad one render alike; the bad one still has
// to be refused, as it is on a new service.
func TestApply_BadVerifyWindowOnALiveService(t *testing.T) {
	for _, window := range []string{"9h", "bogus", "1s"} {
		k, r := idempotenceHarness(t)
		mustApply(t, k, r, mustParse(t, "services: [{name: web, runtime: dockerfile, verify: {window: 2m}}]\n"))
		f := mustParse(t, "services: [{name: web, runtime: dockerfile, verify: {window: "+window+"}}]\n")
		plan := mustPlan(t, k, f)
		if len(plan.Errors) != 1 || !strings.Contains(plan.Errors[0].Message, "verify.window") {
			t.Errorf("%s: plan errors %+v", window, plan.Errors)
		}
		res, err := r.Apply(context.Background(), plan, f, ApplyOpts{})
		if err != nil || len(res.Errors) != 1 || !strings.Contains(res.Errors[0].Message, "verify.window") {
			t.Errorf("%s: apply %v %+v, want one verify.window error", window, err, res)
		}
	}
}

// placement: {} is "any node", not "the project default".
func TestApply_EmptyPlacementOverridesTheProjectDefault(t *testing.T) {
	ctx := context.Background()
	k, r := idempotenceHarness(t)
	mustApply(t, k, r, mustParse(t, "placement: {labels: {region: eu}}\nservices: [{name: web, runtime: dockerfile}]\n"))
	region := func() string {
		env, err := k.GetKusoEnvironment(ctx, "kuso", "shop-web-production")
		if err != nil {
			t.Fatal(err)
		}
		if env.Spec.Placement == nil {
			return ""
		}
		return env.Spec.Placement.Labels["region"]
	}
	if region() != "eu" {
		t.Fatalf("region = %q before the change", region())
	}
	f := mustParse(t, "services: [{name: web, runtime: dockerfile, placement: {}}]\n")
	mustApply(t, k, r, f)
	if region() != "" {
		t.Errorf("region = %q, want none", region())
	}
	if d := planDiff(mustPlan(t, k, f)); d != "" {
		t.Errorf("second plan: %s", d)
	}
}
