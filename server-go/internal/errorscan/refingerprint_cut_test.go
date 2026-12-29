package errorscan

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
)

func TestRefingerprintKeepsTheNameOfACutTraceback(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	now := time.Now()
	raw := truncateForRaw("Traceback (most recent call last):\n" + strings.Repeat("  File \"app/views.py\", line 10, in handler\n", 200) + "KeyError: 'user'")
	for i, msg := range []string{"KeyError: 'user'", "ValueError: bad input"} {
		if err := d.InsertErrorEvent(ctx, db.ErrorEvent{
			Project: "proj", Service: "proj-svc", Env: "production", Pod: "p", Ts: now.Add(time.Duration(i) * time.Second),
			Fingerprint: "old", Message: msg, RawLine: raw,
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := &Scanner{DB: d, Logger: slog.Default()}
	s.applyDefaults()
	if err := s.refingerprintStep(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListErrorEventKeys(ctx, 0, 1<<40, 10)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"KeyError: 'user'", "ValueError: bad input"} {
		if rows[i].Message != want || rows[i].Fingerprint != fingerprintFor(want) {
			t.Errorf("row %d is now %q (%s), want %q", i, rows[i].Message, rows[i].Fingerprint, want)
		}
	}
}
