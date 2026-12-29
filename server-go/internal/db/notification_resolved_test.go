package db

import (
	"context"
	"testing"
)

// A crash or a fired alert stayed in "Needs attention" after the service
// recovered: nothing paired the problem with its all-clear.
func TestNotificationAttention_DropsResolvedEpisodes(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `DELETE FROM "Setting" WHERE key LIKE 'notifications.readUpTo.%'`); err != nil {
		t.Fatal(err)
	}
	events := []NotificationEvent{
		{Type: "pod.crashed", Title: "crash api", Severity: "error", Project: "p", Service: "api", Extra: map[string]string{"env": "production"}},
		{Type: "pod.crashed", Title: "crash api staging", Severity: "warn", Project: "p", Service: "api", Extra: map[string]string{"env": "staging"}},
		{Type: "pod.crashed", Title: "crash web", Severity: "error", Project: "p", Service: "web"},
		{Type: "alert.fired", Title: "rollout failing", Severity: "error", Project: "p", Service: "api", Extra: map[string]string{"rule_id": "r1", "kind": "rollout_failing"}},
		{Type: "alert.fired", Title: "other rule", Severity: "error", Project: "p", Service: "api", Extra: map[string]string{"rule_id": "r2"}},
		{Type: "pod.recovered", Title: "recovered api", Severity: "info", Project: "p", Service: "api", Extra: map[string]string{"env": "production"}},
		{Type: "alert.fired", Title: "resolved r1", Severity: "info", Project: "p", Service: "api", Extra: map[string]string{"rule_id": "r1", "state": "resolved"}},
	}
	for _, e := range events {
		if err := d.InsertNotificationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.ListNotificationEventsForUser(ctx, "carol", 50, false, true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range list {
		got[e.Title] = true
	}
	want := map[string]bool{"crash api staging": true, "crash web": true, "other rule": true}
	if len(got) != len(want) {
		t.Errorf("attention = %v, want %v", got, want)
	}
	for k := range want {
		if !got[k] {
			t.Errorf("attention missing %q (got %v)", k, got)
		}
	}
	if n, _ := d.CountUnreadNotificationEventsForUser(ctx, "carol", true); n != 3 {
		t.Errorf("attention unread = %d, want 3", n)
	}
	scoped, err := d.ListNotificationEventsForProjects(ctx, 50, []string{"p"}, true)
	if err != nil || len(scoped) != 3 {
		t.Errorf("scoped attention = %d rows (err %v), want 3", len(scoped), err)
	}
	all, _ := d.ListNotificationEventsForUser(ctx, "carol", 50, false, false)
	if len(all) != len(events) {
		t.Errorf("full feed = %d rows, want every event (%d)", len(all), len(events))
	}
}

// Failed builds, runs and backups, and the built-in alerts, stayed in
// "Needs attention" for 90 days whatever happened next. Rows written by an
// older server (no rule_id, no branch) must close by the same query.
func TestNotificationAttention_ClosesByOutcome(t *testing.T) {
	t.Parallel()
	type ev = NotificationEvent
	x := func(kv ...string) map[string]string {
		m := map[string]string{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	prod, staging := x("env", "production"), x("env", "staging")
	failed := ev{Type: "build.failed", Severity: "error", Project: "p", Service: "web", Extra: prod}
	several := ev{Type: "build.failed", Severity: "error", Project: "p", Service: "web", Extra: x("envs", "production,staging")}
	old := ev{Type: "build.failed", Severity: "error", Project: "p", Service: "web"}
	built := func(extra map[string]string) ev {
		return ev{Type: "build.succeeded", Project: "p", Service: "web", Extra: extra}
	}
	wave := func(deployed string) ev {
		return ev{Type: "build.succeeded", Project: "p", Extra: x("deployed", deployed)}
	}
	run := func(typ, sev, cmd string) ev {
		return ev{Type: typ, Severity: sev, Project: "p", Service: "web", Extra: x("env", "production", "command", cmd)}
	}
	backup := func(typ, sev, addon string) ev {
		return ev{Type: typ, Severity: sev, Project: "p", Extra: x("kind", "backup", "addon", addon, "job", typ)}
	}
	bump := func(extra map[string]string, sev, body string) ev {
		return ev{Type: "deps.failing", Severity: sev, Project: "p", Service: "web", Body: body, Extra: extra}
	}
	clear := func(rule, project string) ev {
		return ev{Type: "alert.fired", Project: project, Extra: x("rule_id", rule, "state", "resolved")}
	}
	d := openTestDB(t)
	digest := ev{Type: "security.vulnerabilities_found", Severity: "warn", Extra: x("digest", "true")}
	for _, c := range []struct {
		name string
		rows []ev
		open int
	}{
		{"build then deploy", []ev{failed, built(prod)}, 0},
		{"build then deploy elsewhere", []ev{failed, built(staging)}, 1},
		{"build then dry run", []ev{failed, built(x("env", "production", "notDeployed", "true"))}, 1},
		{"build then push of several", []ev{failed, wave("api/production,web/production")}, 0},
		{"build then push without it", []ev{failed, wave("api/production,web/staging")}, 1},
		{"deploy before the failure", []ev{built(prod), failed}, 1},
		{"release run then deploy", []ev{{Type: "run.failed", Severity: "error", Project: "p", Service: "web", Extra: x("env", "production", "kind", "release")}, built(prod)}, 0},
		{"regression then rollback", []ev{{Type: "deploy.regressed", Severity: "error", Project: "p", Service: "web", Extra: prod}, {Type: "deploy.rolledback", Project: "p", Service: "web", Extra: prod}}, 0},
		{"build for two envs, then a preview", []ev{several, built(x("env", "preview-pr-12"))}, 1},
		{"build for two envs, then one of them", []ev{several, built(prod)}, 1},
		{"build for two envs, then each", []ev{several, built(prod), wave("web/staging")}, 0},
		{"build for two envs, then both", []ev{several, built(x("deployed", "web/production,web/staging"))}, 0},
		{"old row without envs, then a preview", []ev{old, built(x("env", "preview-pr-12")), wave("web/preview-pr-12")}, 1},
		{"old row without envs, then production", []ev{old, built(prod)}, 0},
		{"partial push", []ev{{Type: "build.succeeded", Severity: "warn", Project: "p"}}, 0},
		{"run then the same command", []ev{run("run.failed", "error", "migrate"), run("run.succeeded", "", "migrate")}, 0},
		{"run then another command", []ev{run("run.failed", "error", "migrate"), run("run.succeeded", "", "seed")}, 1},
		{"old run row", []ev{{Type: "run.failed", Severity: "error", Project: "p", Service: "web"}, run("run.succeeded", "", "seed")}, 0},
		{"backup", []ev{backup("backup.failed", "error", "db"), backup("backup.succeeded", "", "db")}, 0},
		{"backup of another addon", []ev{backup("backup.failed", "error", "db"), backup("backup.succeeded", "", "cache")}, 1},
		{"platform backups", []ev{{Type: "backup.failed", Severity: "error"}, {Type: "backup.succeeded"}}, 0},
		{"bump branch green", []ev{bump(x("branch", "renovate/a"), "warn", ""), bump(x("branch", "renovate/a", "state", "resolved"), "", "")}, 0},
		{"other bump branch green", []ev{bump(x("branch", "renovate/a"), "warn", ""), bump(x("branch", "renovate/b", "state", "resolved"), "", "")}, 1},
		{"old bump row", []ev{bump(nil, "error", "renovate/a doesn't build: x."), bump(x("branch", "renovate/a", "state", "resolved"), "", "")}, 0},
		{"merged bump regressed, then deploy", []ev{bump(prod, "error", "PR #3 merged"), built(prod)}, 0},
		{"CVEs then a digest", []ev{{Type: "security.vulnerabilities_found", Severity: "error", Project: "p", Service: "web"}, digest}, 1},
		{"CVEs all fixed", []ev{digest, {Type: "security.vulnerabilities_found", Extra: x("digest", "true", "state", "resolved")}}, 0},
		{"host updates", []ev{{Type: "node.updates-available", Severity: "warn"}, {Type: "node.updates-available", Severity: "warn"}}, 1},
		{"host update stuck, then done", []ev{{Type: "node.updates-applied", Severity: "error", Extra: x("node", "n1")}, {Type: "node.updates-applied", Extra: x("node", "n1")}}, 0},
		{"cron ran again", []ev{{Type: "cron.failed", Severity: "warn", Project: "p", Service: "web", Title: "✗ Cron failed · p/p-sync"}, {Type: "cron.failed", Project: "p", Service: "web", Extra: x("cron", "p-sync", "state", "resolved")}}, 0},
		{"old volume alert", []ev{{Type: "alert.fired", Severity: "error", Extra: x("pvc", "data", "namespace", "ns")}, clear("dbpvc:ns/data", "")}, 0},
		{"old forecast is not the volume alert", []ev{{Type: "alert.fired", Severity: "warn", Project: "p", Extra: x("pvc", "data", "namespace", "ns", "kind", "capacity.forecast")}, clear("dbpvc:ns/data", "p")}, 1},
		{"old forecast", []ev{{Type: "alert.fired", Severity: "warn", Project: "p", Extra: x("pvc", "data", "namespace", "ns", "kind", "capacity.forecast")}, clear("forecast:pvc:ns/data", "p")}, 0},
		{"old backlog", []ev{{Type: "alert.fired", Severity: "warn", Extra: x("queued", "7")}, clear("builds:backlog", "")}, 0},
		{"old missing objects", []ev{{Type: "alert.fired", Severity: "error", Project: "p", Title: "✗ Alert · Missing objects · p", Body: "p/web was deployed with x", Extra: x("project", "p")}, clear("missing-objects:p/web", "p")}, 0},
	} {
		if _, err := d.Exec(`DELETE FROM "NotificationEvent"`); err != nil {
			t.Fatal(err)
		}
		for _, e := range c.rows {
			if err := d.InsertNotificationEvent(context.Background(), e); err != nil {
				t.Fatal(err)
			}
		}
		open, err := d.ListAttentionNotificationEvents(context.Background(), 50)
		if err != nil {
			t.Fatal(err)
		}
		if len(open) != c.open {
			t.Errorf("%s: %d open, want %d", c.name, len(open), c.open)
		}
	}
}
