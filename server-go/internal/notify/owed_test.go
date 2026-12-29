package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/failures"
)

// refuse makes every write to one table fail until the returned func runs.
func refuse(t *testing.T, d *db.DB, table string) (heal func()) {
	t.Helper()
	if _, err := d.Exec(`CREATE OR REPLACE FUNCTION test_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TRIGGER test_refuse BEFORE INSERT ON "` + table + `" FOR EACH ROW EXECUTE FUNCTION test_refuse()`); err != nil {
		t.Fatal(err)
	}
	heal = func() {
		if _, err := d.Exec(`DROP TRIGGER IF EXISTS test_refuse ON "` + table + `"`); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(heal)
	return heal
}

func feedInOrder(t *testing.T, d *db.DB) []string {
	t.Helper()
	rows, err := d.ListNotificationEvents(context.Background(), 100, false)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		out = append(out, rows[i].Title)
	}
	return out
}

// Half an event is worse than none: the caller's retry would send the half
// that did land again.
func TestEmitDurable_IsAllOrNothing(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	addChannel(t, d, "one", nil)
	addChannel(t, d, "two", nil)
	disp := New(d, quietLogger(), 0)
	heal := refuse(t, d, "NotificationEvent")
	if err := disp.EmitDurable(BuildFailed("shop", "web", "abc", "boom")); err == nil {
		t.Fatal("reported recorded without a feed row")
	}
	if got := outboxChannels(t, d); len(got) != 0 {
		t.Fatalf("a failed event reached %v", got)
	}
	heal()
	if err := disp.EmitDurable(BuildFailed("shop", "web", "abc", "boom")); err != nil {
		t.Fatal(err)
	}
	if got := outboxChannels(t, d); len(got) != 2 || len(feedInOrder(t, d)) != 1 {
		t.Fatalf("outbox %v, feed %v; want one of each", got, feedInOrder(t, d))
	}
}

func TestEmit_WritesWhatTheDatabaseRefusedOnceItIsBack(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	addChannel(t, d, "ops", nil)
	disp := New(d, quietLogger(), 0)
	hooks := 0
	disp.SetEventHook(func(Event) { hooks++ })
	heal := refuse(t, d, "NotificationOutbox")
	for _, title := range []string{"first", "second"} {
		disp.Emit(Event{Type: EventBuildFailed, Project: "shop", Severity: "error", Title: title})
	}
	if hooks != 0 {
		t.Fatalf("hook ran %d times for events nobody recorded", hooks)
	}
	heal()
	disp.Emit(Event{Type: EventBuildSucceeded, Project: "shop", Title: "third"})
	if got := strings.Join(feedInOrder(t, d), ","); got != "first,second,third" {
		t.Fatalf("feed = %s, want the owed events first", got)
	}
	if got := outboxChannels(t, d); len(got) != 3 || hooks != 3 {
		t.Fatalf("outbox rows = %d, hooks = %d, want 3 and 3", len(got), hooks)
	}
}

func TestDirectFallback_LeavesItsFeedRowForLater(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	addChannel(t, d, "ops", nil)
	disp := New(d, quietLogger(), 0)
	disp.directSendFn = func(context.Context, db.Notification, Event) error { return nil }
	disp.Emit(BuildSucceeded("shop", "web", "abc", "")) // reads the channels
	before := len(outboxChannels(t, d))
	heal := refuse(t, d, "NotificationOutbox")
	if err := disp.EmitDurable(PlatformUnhealthy("registry", "kuso", "no ready pod", time.Now())); err != nil {
		t.Fatal(err)
	}
	heal()
	if err := disp.flushOwed(context.Background()); err != nil {
		t.Fatal(err)
	}
	open, err := disp.OpenEvents(context.Background(), EventPlatformUnhealthy)
	if err != nil || len(open) != 1 {
		t.Fatalf("open platform rows = %d, %v; want 1", len(open), err)
	}
	if got := len(outboxChannels(t, d)); got != before {
		t.Fatalf("the page went out again: %d outbox rows, had %d", got, before)
	}
}

func TestEmit_StoresAndSendsNoCredentials(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	addChannel(t, d, "ops", nil)
	disp := New(d, quietLogger(), 0)
	cls := &failures.Classification{Kind: failures.KindGeneric, LineHint: "connect postgres://app:hunter22@db/app"}
	err := disp.EmitDurable(Event{
		Type: EventPodCrashed, Project: "shop", Service: "web", Severity: "error", Title: "crash",
		Body: "exit: DB_PASSWORD=hunter22", Description: "DB_PASSWORD=hunter22",
		LogTail: "boot\x00\xff\nurl postgres://app:hunter22@db/app\n", Classification: cls,
		Fields: []EventField{{Name: "Error", Value: "TOKEN=hunter22"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, _ := d.ListNotificationEvents(context.Background(), 1, false)
	stored, _ := json.Marshal(rows)
	var payload string
	if err := d.QueryRow(`SELECT "payload"::text FROM "NotificationOutbox"`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{string(stored), payload} {
		if strings.Contains(s, "hunter22") {
			t.Errorf("credential in %s", s)
		}
	}
	if !strings.Contains(payload, "boot") || !strings.Contains(cls.LineHint, "hunter22") {
		t.Error("the log tail is gone, or the caller's event was changed")
	}
}

func TestEmitDurable_ClosedDispatcherSaysSo(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	disp := New(d, quietLogger(), 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	disp.Run(ctx)
	if err := disp.EmitDurable(BuildSucceeded("shop", "web", "abc", "")); !errors.Is(err, errClosed) {
		t.Fatalf("err = %v", err)
	}
}
