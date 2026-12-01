package previewdb

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

// C-8: a PR reopened while its clones are being dropped keeps the rest.
func TestDeletePRAddons_StopsWhenReopened(t *testing.T) {
	ctx := context.Background()
	for _, reopen := range []bool{false, true} {
		clones := make([]*kube.KusoAddon, 0, 2)
		for _, n := range []string{"db-pr-7", "cache-pr-7"} {
			a := addonCR("alpha", n, "redis")
			a.Labels[kube.LabelEnv], a.Labels[previewPRLabel] = "preview-pr-7", "7"
			clones = append(clones, a)
		}
		c, _ := newTestCloner(t, "alpha", clones...)
		asked := 0
		if err := c.DeletePRAddons(ctx, "alpha", 7, func(context.Context) bool {
			asked++
			return !reopen || asked == 1
		}); err != nil {
			t.Fatal(err)
		}
		left, err := c.Addons.List(ctx, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{false: 0, true: 1}[reopen]; len(left) != want || asked != 2 {
			t.Errorf("reopen=%v: %d clones left (want %d), asked %d times", reopen, len(left), want, asked)
		}
	}
}
