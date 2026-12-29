package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestDeployVerdicts(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	row := func(env string, at time.Time, state, build string) *DeployVerdict {
		return &DeployVerdict{Namespace: "kuso", EnvName: "shop-web-" + env, Project: "shop", Service: "web", Env: env,
			Build: build, DeployedAt: at, ServingSince: at, WindowEndsAt: at.Add(2 * time.Minute), State: state}
	}
	base := row("production", t0, "baseline", "b1")
	if ok, err := d.InsertDeployVerdict(ctx, base); err != nil || !ok {
		t.Fatalf("insert baseline: %v %v", ok, err)
	}
	again := row("production", t0, "watching", "b1")
	if ok, err := d.InsertDeployVerdict(ctx, again); err != nil || ok {
		t.Fatalf("same rollout inserted twice: %v %v", ok, err)
	}
	watch := row("production", t0.Add(time.Hour), "watching", "b2")
	if _, err := d.InsertDeployVerdict(ctx, watch); err != nil {
		t.Fatal(err)
	}
	staging := row("staging", t0.Add(30*time.Minute), "watching", "b2")
	if _, err := d.InsertDeployVerdict(ctx, staging); err != nil {
		t.Fatal(err)
	}

	latest, err := d.LatestDeployVerdicts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := latest["kuso/shop-web-production"]; got.ID != watch.ID || got.State != "watching" {
		t.Fatalf("latest production = %+v, want the b2 row", got)
	}

	watch.State, watch.Summary, watch.DecidedAt = "regressed", "new errors", t0.Add(time.Hour+2*time.Minute)
	watch.Evidence = []byte(`[{"kind":"new_errors"}]`)
	if ok, err := d.DecideDeployVerdict(ctx, *watch); err != nil || !ok {
		t.Fatalf("decide: %v %v", ok, err)
	}
	if ok, err := d.DecideDeployVerdict(ctx, *watch); err != nil || ok {
		t.Fatalf("a decided row was decided again: %v %v", ok, err)
	}
	if err := d.SetDeployVerdictGuard(ctx, watch.ID, "reverted", "back to b1"); err != nil {
		t.Fatal(err)
	}

	list, err := d.ListDeployVerdicts(ctx, "shop", "web", "production", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Build != "b2" || list[0].State != "regressed" || list[0].Guard != "reverted" || string(list[0].Evidence) != `[{"kind": "new_errors"}]` {
		t.Fatalf("list = %+v, want only the decided b2 row (baseline hidden)", list)
	}
	if all, _ := d.ListDeployVerdicts(ctx, "shop", "web", "", 10); len(all) != 2 {
		t.Fatalf("all envs = %d rows, want 2", len(all))
	}

	byBuild, err := d.DeployVerdictsByBuild(ctx, "shop", "web", []string{"b1", "b2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byBuild["b1"]) != 0 || len(byBuild["b2"]) != 2 || byBuild["b2"][0].Env != "production" {
		t.Fatalf("by build = %+v", byBuild)
	}

	n, err := d.PruneDeployVerdicts(ctx, t0.Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pruned %d, want only the superseded baseline", n)
	}
	latest, _ = d.LatestDeployVerdicts(ctx)
	if len(latest) != 2 {
		t.Fatalf("every env keeps its newest row, got %d", len(latest))
	}
}

// Every environment's newest row, whatever sorts next to it.
func TestLatestDeployVerdicts_EveryEnvironment(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if none, err := d.LatestDeployVerdicts(ctx); err != nil || len(none) != 0 {
		t.Fatalf("empty table: %v, %v", none, err)
	}
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	want := map[string]int64{}
	for _, key := range [][2]string{{"a", "z"}, {"b", "a"}, {"b", "a-staging"}, {"b", "b"}, {"ba", ""}} {
		for i := range 3 {
			at := t0.Add(time.Duration((i*2)%3) * time.Hour) // the newest is inserted second
			v := &DeployVerdict{Namespace: key[0], EnvName: key[1], DeployedAt: at, ServingSince: at, WindowEndsAt: at, State: "good"}
			if _, err := d.InsertDeployVerdict(ctx, v); err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				want[key[0]+"/"+key[1]] = v.ID
			}
		}
	}
	got, err := d.LatestDeployVerdicts(ctx)
	if err != nil || len(got) != len(want) {
		t.Fatalf("got %d environments, %v; want %d", len(got), err, len(want))
	}
	for k, id := range want {
		if got[k].ID != id {
			t.Errorf("%s = row %d, want %d", k, got[k].ID, id)
		}
	}
}

func TestNewErrorFingerprints(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	deploy := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
	ev := func(fp string, at time.Time, n int64, env string) ErrorEvent {
		return ErrorEvent{Project: "shop", Service: "shop-web", Env: env, Pod: "p", Fingerprint: fp, Message: fp + " boom", Ts: at, Count: n}
	}
	events := []ErrorEvent{
		ev("old", deploy.Add(-3*time.Hour), 4, "production"),
		ev("old", deploy.Add(time.Minute), 9, "production"),
		ev("fresh", deploy.Add(2*time.Minute), 3, "production"),
		ev("fresh", deploy.Add(3*time.Minute), 2, "production"),
		ev("rare", deploy.Add(4*time.Minute), 1, "production"),
		ev("elsewhere", deploy.Add(time.Minute), 7, "staging"),
		ev("late", deploy.Add(30*time.Minute), 7, "production"),
	}
	if err := d.RecordErrors(ctx, events, nil); err != nil {
		t.Fatal(err)
	}
	got, err := d.NewErrorFingerprints(ctx, "shop", "shop-web", "production", ReplicaSetRef{}, deploy, deploy.Add(10*time.Minute), 7*24*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Fingerprint != "fresh" || got[0].Count != 5 || got[1].Fingerprint != "rare" {
		t.Fatalf("new fingerprints = %+v, want fresh(5) then rare", got)
	}
}

// npm logs "signal SIGTERM" as an error when a deploy stops the old pod.
func TestNewErrorFingerprints_LeavesReplacedPodsOut(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 43) + "-production" // the pod name loses part of the hash
	for _, dep := range []string{"shop-web-production", long} {
		d := openTestDB(t)
		ctx := context.Background()
		deploy := time.Now().UTC().Truncate(time.Minute).Add(-10 * time.Minute)
		pod := func(prefix string) string { return prefix[:min(len(prefix), maxPodPrefix)] + "x2x4z" }
		ev := func(fp, pod string, n int64) ErrorEvent {
			return ErrorEvent{Project: "shop", Service: "shop-web", Env: "production", Pod: pod, Fingerprint: fp, Message: fp, Ts: deploy.Add(time.Minute), Count: n}
		}
		if err := d.RecordErrors(ctx, []ErrorEvent{
			ev("sigterm", pod(dep+"-5d9f7c8b6d-"), 9), ev("new", pod(dep+"-7c6b5f4d9c-"), 8), ev("hook", pod("shop-web-production-release-1a2b3c-"), 7),
		}, nil); err != nil {
			t.Fatal(err)
		}
		got, err := d.NewErrorFingerprints(ctx, "shop", "shop-web", "production", ReplicaSetRef{Deployment: dep, Name: dep + "-7c6b5f4d9c"}, deploy, deploy.Add(10*time.Minute), 7*24*time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Fingerprint != "new" || got[1].Fingerprint != "hook" {
			t.Errorf("%s: %+v, want the new pod's and the release hook's errors", dep, got)
		}
	}
}

func TestRequestSamples(t *testing.T) {
	t.Parallel()
	d := openTestDB(t).AsLogDB()
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE "HttpRequest" RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	rows := []HTTPRequest{
		{Ts: now.Add(-time.Minute), Project: "shop", Service: "shop-web", Env: "production", Host: "h", Method: "GET", Path: "/", Status: 200, DurationMs: 12, Sampled: true},
		{Ts: now.Add(-30 * time.Second), Project: "shop", Service: "shop-web", Env: "production", Host: "h", Method: "GET", Path: "/", Status: 502, DurationMs: 40},
		{Ts: now.Add(-30 * time.Second), Project: "shop", Service: "shop-web", Env: "staging", Host: "h", Method: "GET", Path: "/", Status: 500, DurationMs: 40},
		{Ts: now.Add(-2 * time.Hour), Project: "shop", Service: "shop-web", Env: "production", Host: "h", Method: "GET", Path: "/", Status: 500, DurationMs: 40},
	}
	if err := d.InsertHTTPRequests(ctx, rows); err != nil {
		t.Fatal(err)
	}
	got, err := d.RequestSamples(ctx, "shop", "shop-web", "production", now.Add(-time.Hour), now, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Status != 502 || got[1] != (RequestSample{Status: 200, DurationMs: 12, Sampled: true}) {
		t.Fatalf("samples = %+v", got)
	}
}

func TestSupersedeDeployVerdicts(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	t0 := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	states := map[string]string{"old": "watching", "judged": "healthy", "new": "watching"}
	for i, build := range []string{"old", "judged", "new"} {
		at := t0.Add(time.Duration(i) * time.Minute)
		if _, err := d.InsertDeployVerdict(ctx, &DeployVerdict{Namespace: "kuso", EnvName: "shop-web-production", Project: "shop", Service: "web", Env: "production",
			Build: build, DeployedAt: at, ServingSince: at, WindowEndsAt: at, State: states[build]}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.SupersedeDeployVerdicts(ctx, "kuso", "shop-web-production", t0.Add(2*time.Minute), "inconclusive", "replaced", t0); err != nil {
		t.Fatal(err)
	}
	states["old"] = "inconclusive"
	rows, err := d.ListDeployVerdicts(ctx, "shop", "web", "", 10)
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %+v", err, rows)
	}
	for _, r := range rows {
		if r.State != states[r.Build] {
			t.Errorf("%s: %s, want %s", r.Build, r.State, states[r.Build])
		}
	}
}
