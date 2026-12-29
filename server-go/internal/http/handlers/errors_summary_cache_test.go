package handlers

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/db/dbtest"
)

// SC-4: the home page and the canvas poll the summary from every open tab.
func TestErrorSummaryIsCachedUntilAResolve(t *testing.T) {
	t.Parallel()
	d := dbtest.Open(t)
	ctx := context.Background()
	h := &ErrorsHandler{DB: d, Logger: slog.Default()}
	add := func(id int64) {
		t.Helper()
		if err := d.RecordErrors(ctx, []db.ErrorEvent{{Project: "p", Service: "p-web", Pod: "w", Fingerprint: "a", Message: "boom",
			Ts: time.Now().Add(-time.Minute), Count: 3, LastLogID: id}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int64 {
		t.Helper()
		got, err := h.summarizeCached(ctx, []string{"p"}, "", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return got["p"]["web"].Occurrences
	}
	add(1)
	if n := count(); n != 3 {
		t.Fatalf("first read = %d", n)
	}
	add(2)
	if n := count(); n != 3 {
		t.Fatalf("second read = %d, want the cached 3", n)
	}
	h.summaries.reset()
	if n := count(); n != 6 {
		t.Fatalf("after a reset = %d, want 6", n)
	}
}
