package spec

import (
	"context"
	"testing"
)

func TestApply_ScaleToZeroOnCreate(t *testing.T) {
	k, r := idempotenceHarness(t)
	f := mustParse(t, "services: [{name: web, runtime: dockerfile, scale: {min: 0}}]\n")
	mustApply(t, k, r, f)
	svc, err := k.GetKusoService(context.Background(), "kuso", "shop-web")
	if err != nil {
		t.Fatal(err)
	}
	if got := svc.Spec.Scale.MinValue(); got != 0 {
		t.Errorf("min after the first apply = %d, want 0", got)
	}
	if d := planDiff(mustPlan(t, k, f)); d != "" {
		t.Errorf("second plan: %s", d)
	}
}
