package handlers

import (
	"log/slog"
	"testing"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

// A deleted project's open feed rows never close, and a restored
// variables Secret (info) is not something to act on.
func TestNeedsFeed_DropsGoneProjectsAndInfoRestores(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := t.Context()
	for _, e := range []db.NotificationEvent{
		{Type: "platform.unhealthy", Severity: "warn", Project: "gone", Service: "api", Title: "⚠ gone/api · variables Secret restored", Extra: map[string]string{"component": "variables"}},
		{Type: "platform.unhealthy", Severity: "info", Project: "p1", Service: "web", Title: "⚠ p1/web · variables Secret restored", Extra: map[string]string{"component": "variables"}},
		{Type: "platform.unhealthy", Severity: "error", Project: "p2", Service: "web", Title: "✗ p2/web · variables Secret deleted, not restored", Extra: map[string]string{"component": "variables"}},
	} {
		if err := d.InsertNotificationEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	h := &ProjectsHandler{Svc: newSummaryFake(), DB: d, Logger: slog.Default()}
	items, err := h.needsFeed(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Project != "p2" {
		t.Fatalf("items = %+v, want only p2's unrestored secret", items)
	}
}
