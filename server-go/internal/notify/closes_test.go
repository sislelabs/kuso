package notify

import (
	"context"
	"slices"
	"testing"

	"kuso/server/internal/db"
)

// openTitles returns the titles of the rows needing attention, sorted.
func openTitles(t *testing.T, d *db.DB) []string {
	t.Helper()
	list, err := d.ListAttentionNotificationEvents(context.Background(), 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range list {
		out = append(out, e.Title)
	}
	slices.Sort(out)
	return out
}

func emitAll(t *testing.T, disp *Dispatcher, events ...Event) {
	t.Helper()
	for _, e := range events {
		if err := disp.EmitDurable(e); err != nil {
			t.Fatal(err)
		}
	}
}

func expectOpen(t *testing.T, d *db.DB, want ...string) {
	t.Helper()
	if got := openTitles(t, d); !slices.Equal(got, want) {
		t.Errorf("open = %q, want %q", got, want)
	}
}

func TestPreviewRemoved_ClosesThatPreviewOnly(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	addChannel(t, d, "ops", nil)
	disp := New(d, quietLogger(), 8)
	fail := func(title, project, service, env string) Event {
		return Event{Type: EventBuildFailed, Title: title, Severity: "warn", Project: project, Service: service, Env: env}
	}
	emitAll(t, disp,
		fail("gone", "shop", "web", "preview-pr-7"),
		fail("other PR", "shop", "web", "preview-pr-77"),
		fail("other project", "blog", "web", "preview-pr-7"),
		fail("other service", "shop", "api", "preview-pr-7"),
		fail("production", "shop", "web", "production"),
		Event{Type: EventRunFailed, Title: "gone run", Severity: "warn", Project: "shop", Service: "web", Env: "preview-pr-7"},
		Event{Type: EventPodCrashed, Title: "gone crash", Severity: "warn", Project: "shop", Service: "web", Env: "preview-pr-7"},
	)
	sent := outboxRows(t, d)
	if err := disp.PreviewRemoved(context.Background(), "shop", "preview-pr-7", []string{"web"}); err != nil {
		t.Fatal(err)
	}
	expectOpen(t, d, "other PR", "other project", "other service", "production")
	if n := outboxRows(t, d); n != sent {
		t.Errorf("closing the rows sent %d messages", n-sent)
	}

	// With nothing open, nothing is written.
	rows := len(feedTitles(t, d))
	if err := disp.PreviewRemoved(context.Background(), "shop", "preview-pr-7", []string{"web"}); err != nil {
		t.Fatal(err)
	}
	if n := len(feedTitles(t, d)); n != rows {
		t.Errorf("a second removal wrote %d rows", n-rows)
	}
}

func outboxRows(t *testing.T, d *db.DB) (n int) {
	t.Helper()
	if err := d.QueryRow(`SELECT COUNT(*) FROM "NotificationOutbox"`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func feedTitles(t *testing.T, d *db.DB) (out []string) {
	t.Helper()
	list, err := d.ListNotificationEvents(context.Background(), 200, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		out = append(out, e.Title)
	}
	return out
}

func TestPushHandled_ClosesTheDeliveryItMakesUpFor(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 8)
	fail := func(title, body string, p PushEvent) Event {
		return Event{Type: EventBuildFailed, Title: title, Body: body, Severity: "error", Extra: p.Extra()}
	}
	emitAll(t, disp,
		fail("main", "", PushEvent{Key: "push:acme/shop@refs/heads/main", ID: "d1"}),
		fail("dev", "", PushEvent{Key: "push:acme/shop@refs/heads/dev", ID: "d2"}),
		fail("keyless", "", PushEvent{ID: "d3"}),
		Event{Type: EventBuildFailed, Title: "old row", Severity: "error",
			Body: "kuso could not finish handling push delivery d4: timeout. Redeliver it."},
		Event{Type: EventBuildFailed, Title: "dropped", Severity: "error", Body: "kuso refused push delivery d5 from installation 1"},
		Event{Type: EventBuildFailed, Title: "a service", Severity: "error", Project: "shop", Service: "web", Env: "production"},
	)
	handled := func(p PushEvent) {
		t.Helper()
		if err := disp.PushHandled(context.Background(), p); err != nil {
			t.Fatal(err)
		}
	}
	handled(PushEvent{Key: "push:acme/shop@refs/heads/other", ID: "d9"})
	handled(PushEvent{})
	expectOpen(t, d, "a service", "dev", "dropped", "keyless", "main", "old row")
	handled(PushEvent{Key: "push:acme/shop@refs/heads/main", ID: "d10"})
	expectOpen(t, d, "a service", "dev", "dropped", "keyless", "old row")
	handled(PushEvent{ID: "d3"})
	expectOpen(t, d, "a service", "dev", "dropped", "old row")
	handled(PushEvent{Key: "push:acme/shop@refs/heads/x", ID: "d4"})
	expectOpen(t, d, "a service", "dev", "dropped")
}

func TestCloseMistypedRuns_ClosesTheCorrectedCommand(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 8)
	fail := func(title, service, env, why string, cmd ...string) {
		t.Helper()
		e := RunFailed("shop", service, env, "r", cmd, "", why, 0)
		e.Title = title
		emitAll(t, disp, e)
	}
	fail("typo", "web", "production", "the command exited with code 1", "npm", "run", "migarte")
	fail("other env", "web", "staging", "the command exited with code 1", "npm", "run", "migarte")
	fail("other service", "api", "production", "the command exited with code 1", "npm", "run", "migarte")
	fail("other command", "web", "production", "the command exited with code 1", "npm", "run", "seed")
	ok := RunSucceeded("shop", "web", "r2", []string{"npm", "run", "migrate"}, "", 0)
	ok.Env = "production"
	if err := disp.CloseMistypedRuns(context.Background(), &ok); err != nil {
		t.Fatal(err)
	}
	emitAll(t, disp, ok)
	expectOpen(t, d, "other command", "other env", "other service")
}

func TestCorrects(t *testing.T) {
	t.Parallel()
	const exit1, notFound, noStart = "the command exited with code 1", "the command exited with code 127", "the command could not be started: not found"
	for _, tc := range []struct {
		failed, why, ran string
		want             bool
	}{
		{"npm run migarte", exit1, "npm run migrate", true},
		{"npm run db:migrat", exit1, "npm run db:migrate", true},
		{"node scripts/bakfill.js", exit1, "node scripts/backfill.js", true},
		{"prisma migrate deploy", notFound, "npx prisma migrate deploy", true},
		{"prisma migrate deploy", noStart, "./node_modules/.bin/prisma migrate deploy", true},
		{"nmp run seed", notFound, "npm run seed", true},

		{"npm run migrate", exit1, "npm run seed", false},
		{"npm run migrate", exit1, "npm run migrate --force", false},
		{"nmp run seed", exit1, "npm run seed", false},
		{"prisma migrate deploy", exit1, "npx prisma migrate deploy", false},
		{"prisma migrate deploy", notFound, "echo ok", false},
		{"sync tenant-a", exit1, "sync tenant-b", false},
		{"import part1", exit1, "import part2", false},
		{"import orders2024", exit1, "import orders2025", false},
		{"import-eu users", exit1, "import-us users", false},
		{"node migarte.js usres", exit1, "node migrate.js users", false},
		{"node a.js …", exit1, "node a.js …", false},
		{"", exit1, "npm run seed", false},
	} {
		if got := corrects(tc.ran, tc.failed, tc.why); got != tc.want {
			t.Errorf("%q (%s) then %q: corrects = %v, want %v", tc.failed, tc.why, tc.ran, got, tc.want)
		}
	}
}

func TestUptimeDown_NamesItsServicesForTheFeed(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 8)
	web, api := UptimeTarget{Service: "web"}, UptimeTarget{Service: "api"}
	down := UptimeDown("shop", []UptimeTarget{web, api})
	down.Title, down.Body = "both", "" // the names must not depend on the text
	emitAll(t, disp, down, UptimeRecovered("shop", []UptimeTarget{web}))
	expectOpen(t, d, "both")
	emitAll(t, disp, UptimeRecovered("shop", []UptimeTarget{api}))
	expectOpen(t, d)
}
