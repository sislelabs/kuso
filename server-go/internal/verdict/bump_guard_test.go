package verdict

import (
	"context"
	"errors"
	"testing"
	"time"

	"kuso/server/internal/db"
)

type fakeBumps struct {
	pr        BumpPR
	isBump    bool
	err       error
	asked     int
	regressed []db.DeployVerdict
}

func (f *fakeBumps) Origin(context.Context, Env, db.DeployVerdict) (BumpPR, bool, error) {
	f.asked++
	return f.pr, f.isBump, f.err
}

func (f *fakeBumps) Regressed(_ context.Context, _ Env, v db.DeployVerdict, _ BumpPR) {
	f.regressed = append(f.regressed, v)
}

var renovatePR = BumpPR{Owner: "acme", Repo: "shop", InstallationID: 9, Number: 41, Title: "Update next to v15.1", HeadRef: "renovate/next-15.x", URL: "https://github.com/acme/shop/pull/41"}

func TestWatcherGuardActsForABumpDeploy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	bumps := &fakeBumps{pr: renovatePR, isBump: true}
	r.w.Bumps = bumps
	r.regress(env("b2", "reg/web:2", time.Time{}))
	got := r.row(1)
	if got.State != StateRegressed || got.Guard != GuardReverted || len(r.acts.reverts) != 1 {
		t.Fatalf("bump deploy with guard off: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if len(bumps.regressed) != 1 || bumps.regressed[0].Guard != GuardReverted {
		t.Fatalf("Regressed calls %+v, want one after the guard went back", bumps.regressed)
	}
}

func TestWatcherGuardOffForANonBumpDeploy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	bumps := &fakeBumps{}
	r.w.Bumps = bumps
	r.regress(env("b2", "reg/web:2", time.Time{}))
	if got := r.row(1); got.Guard != "" || len(r.acts.reverts) != 0 {
		t.Fatalf("non-bump deploy with guard off: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if bumps.asked != 1 || len(bumps.regressed) != 0 {
		t.Fatalf("asked=%d regressed=%d, want one lookup and no bump reaction", bumps.asked, len(bumps.regressed))
	}
}

func TestWatcherBumpLookupErrorFallsBackToTheServiceSetting(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	bumps := &fakeBumps{pr: renovatePR, isBump: true, err: errors.New("github: 502")}
	r.w.Bumps = bumps
	r.regress(env("b2", "reg/web:2", time.Time{}))
	got := r.row(1)
	if got.State != StateRegressed || got.Guard != "" || len(r.acts.reverts) != 0 || len(bumps.regressed) != 0 {
		t.Fatalf("lookup error: %+v reverts=%d regressed=%d", got, len(r.acts.reverts), len(bumps.regressed))
	}
	if len(*r.sent) != 1 {
		t.Fatalf("events %d, want the regressed verdict still notified", len(*r.sent))
	}
}

func TestWatcherBumpGuardHonoursHoldReason(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	bumps := &fakeBumps{pr: renovatePR, isBump: true}
	r.w.Bumps = bumps
	e := env("b2", "reg/web:2", time.Time{})
	e.ReleaseHook = true
	r.regress(e)
	if got := r.row(1); got.Guard != GuardHeld || len(r.acts.reverts) != 0 {
		t.Fatalf("bump past a release hook: %+v reverts=%d", got, len(r.acts.reverts))
	}
	if len(bumps.regressed) != 1 || bumps.regressed[0].Guard != GuardHeld {
		t.Fatalf("Regressed calls %+v, want one with the hold", bumps.regressed)
	}
}

func TestWatcherBumpLookupOnlyForProduction(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	bumps := &fakeBumps{pr: renovatePR, isBump: true}
	r.w.Bumps = bumps
	e := env("b2", "reg/web:2", time.Time{})
	e.Name, e.Group = "shop-web-staging", "staging"
	r.regress(e)
	if bumps.asked != 0 || len(r.acts.reverts) != 0 {
		t.Fatalf("staging: asked=%d reverts=%d, want no bump lookup", bumps.asked, len(r.acts.reverts))
	}
}
