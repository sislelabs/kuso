package verdict

import (
	"context"
	"os"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// realErrors answers NewErrorFingerprints from Postgres, the rest from memStore.
type realErrors struct {
	*memStore
	d *db.DB
}

func (r realErrors) NewErrorFingerprints(ctx context.Context, p, s, e string, rs db.ReplicaSetRef, from, to time.Time, lb time.Duration, n int) ([]db.NewErrorGroup, error) {
	return r.d.NewErrorFingerprints(ctx, p, s, e, rs, from, to, lb, n)
}

// b2 misses an env var and logs errors. The user sets it (same image, new
// rollout): the errors from before must not make the fix a regression.
func TestWatcherConfigFixIsNotBlamedForTheOldErrors(t *testing.T) {
	dsn := os.Getenv("KUSO_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("KUSO_TEST_PG_DSN not set")
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	r := newRig(t)
	r.now = time.Now().UTC().Truncate(time.Minute).Add(-30 * time.Minute)
	r.w.DB = realErrors{r.store, d}
	mk := func(build, image, rs string, promoted time.Time) Env {
		e := env(build, image, r.now)
		e.PromotedAt, e.ReleaseHook, e.ReplicaSet = promoted, true, "shop-web-production-"+rs
		e.Verify = &kube.KusoServiceVerify{Guard: true}
		return e
	}
	logged := func(fp, rs string, at time.Time) {
		t.Helper()
		if err := d.RecordErrors(context.Background(), []db.ErrorEvent{{Project: "shop", Service: "shop-web", Env: "production", Pod: "shop-web-production-" + rs + "-x2x4z",
			Fingerprint: fp, Message: fp, Ts: at, Count: 5}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	r.tick(mk("b1", "reg/web:1", "aaaaaaaaa1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Minute)
	promoted := r.now.Add(-20 * time.Second)
	e2 := mk("b2", "reg/web:2", "aaaaaaaaa2", promoted)
	r.tick(e2)
	logged("STRIPE_KEY is not set", "release-b2-0a1b2c3d", r.now.Add(time.Minute))
	r.now = r.now.Add(3 * time.Minute)
	r.tick(e2)
	if got := r.row(1); got.State != StateRegressed {
		t.Fatalf("deploy without the variable: %s %s", got.State, got.Summary)
	}
	r.now = r.now.Add(7 * time.Minute)
	fix := mk("b2", "reg/web:2", "aaaaaaaaa3", promoted)
	r.tick(fix)
	logged("npm error signal SIGTERM", "aaaaaaaaa2", r.now.Add(time.Second))
	r.now = r.now.Add(3 * time.Minute)
	r.tick(fix)
	if got := r.row(2); got.State != StateHealthy {
		t.Errorf("the fix: %s guard=%s %s", got.State, got.Guard, got.Summary)
	}
}

func TestWatcherEndsTheCheckOfAReplacedVersion(t *testing.T) {
	r := newRig(t)
	r.tick(env("b1", "reg/web:1", r.now.Add(-time.Hour)))
	r.now = r.now.Add(time.Hour)
	r.tick(env("b2", "reg/web:2", r.now))
	r.now = r.now.Add(30 * time.Second)
	r.tick(env("b3", "reg/web:3", r.now))
	if got := r.row(1); got.State != StateInconclusive || got.Summary != SupersededSummary || got.DecidedAt.IsZero() {
		t.Errorf("replaced version: %+v", got)
	}
	if got := r.row(2); got.State != StateWatching {
		t.Errorf("new version: %s", got.State)
	}
}
