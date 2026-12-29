package db

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// SCL6-1: one global ring of 200 rows let other projects' successes push an
// unresolved failure out of "Needs attention" within hours.
func TestNotificationRetention_PerProjectAndKeepsOpenProblems(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "NotificationEvent"`); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "build.failed", Title: "quiet broke", Severity: "error", Project: "quiet", Service: "api"}); err != nil {
		t.Fatal(err)
	}
	for i := range 400 {
		if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "build.succeeded", Title: "ok", Severity: "info", Project: fmt.Sprintf("busy%d", i%99), Service: "web"}); err != nil {
			t.Fatal(err)
		}
	}
	inQuiet, err := d.ListNotificationEventsInProject(ctx, "quiet", 50, true)
	if err != nil || len(inQuiet) != 1 {
		t.Fatalf("quiet's attention = %d rows (%v), want its failure", len(inQuiet), err)
	}
	att, err := d.ListAttentionNotificationEvents(ctx, 50)
	if err != nil || len(att) != 1 {
		t.Fatalf("attention = %d rows (%v), want the failure", len(att), err)
	}

	// One project's own flood is still capped.
	for range notificationProjectCap + 50 {
		if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "build.succeeded", Title: "ok", Severity: "info", Project: "loud"}); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "NotificationEvent" WHERE "project" = 'loud'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n > notificationProjectCap+2 {
		t.Errorf("loud keeps %d rows, want at most %d", n, notificationProjectCap+2)
	}

	// Age: closed and informational rows go; an open problem stays.
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "pod.crashed", Title: "crash then fine", Severity: "error", Project: "quiet", Service: "web"}); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertNotificationEvent(ctx, NotificationEvent{Type: "pod.recovered", Title: "fine", Severity: "info", Project: "quiet", Service: "web"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE "NotificationEvent" SET "createdAt" = "createdAt" - interval '30 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PruneNotificationEvents(ctx, time.Now().AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	var titles []string
	rows, err := d.QueryContext(ctx, `SELECT "title" FROM "NotificationEvent" ORDER BY "id"`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		titles = append(titles, s)
	}
	if len(titles) != 1 || titles[0] != "quiet broke" {
		t.Errorf("after the age prune: %v, want only the open failure", titles)
	}
	if _, err := d.PruneNotificationEvents(ctx, time.Now().AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE "NotificationEvent" SET "createdAt" = "createdAt" - interval '90 days'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PruneNotificationEvents(ctx, time.Now().AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM "NotificationEvent"`).Scan(&n); err != nil || n != 0 {
		t.Errorf("an open problem older than %s is kept: %d rows (%v)", openProblemMaxAge, n, err)
	}
}
