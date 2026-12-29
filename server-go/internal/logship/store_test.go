package logship

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"kuso/server/internal/db"
)

// 2026-12-29: a burst of long base64 lines took the search index longer than
// the time limit. The batch was retried whole, grew with every new line, and
// no log was stored for 87 minutes.
func TestFlush_SlowBatchDoesNotBlockLaterLines(t *testing.T) {
	var stored []string
	s := &Shipper{Logger: slog.New(slog.DiscardHandler), insertTimeout: 20 * time.Millisecond}
	s.insert = func(ctx context.Context, lines []db.LogLine) error {
		slow := 0
		for _, l := range lines {
			if strings.HasPrefix(l.Line, "slow") {
				slow++
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(slow) * time.Millisecond / 4):
		}
		for _, l := range lines {
			stored = append(stored, l.Line)
		}
		return nil
	}
	var want []string
	add := func(prefix string, n int) {
		for i := range n {
			l := prefix + strconv.Itoa(i)
			want, s.buf = append(want, l), append(s.buf, db.LogLine{Line: l})
		}
	}
	add("slow", 500)
	add("fast", 200)
	for range 5 {
		s.flush(t.Context())
	}
	if strings.Join(stored, ",") != strings.Join(want, ",") {
		t.Fatalf("stored %d of %d lines, or out of order; %d still waiting", len(stored), len(want), len(s.buf))
	}
}

func TestFlush_OutageKeepsTheNewestLines(t *testing.T) {
	s := &Shipper{Logger: slog.New(slog.DiscardHandler), insertTimeout: time.Second}
	s.insert = func(context.Context, []db.LogLine) error { return context.Canceled }
	for i := range bufMaxLines + 7 {
		s.buf = append(s.buf, db.LogLine{Line: strconv.Itoa(i)})
	}
	lost := int64(0)
	s.OnLost = func(_ context.Context, n int64) { lost += n }
	s.flush(t.Context())
	if lost != 7 {
		t.Errorf("reported %d lost lines, want 7", lost)
	}
	if len(s.buf) != bufMaxLines || s.buf[0].Line != "7" {
		t.Fatalf("kept %d lines from %q, want the newest %d", len(s.buf), s.buf[0].Line, bufMaxLines)
	}
}

func TestAppend_BufferStaysBoundedWhileAStoreIsSlow(t *testing.T) {
	s := &Shipper{Logger: slog.New(slog.DiscardHandler)}
	s.flushing.Store(true) // a store is under way
	line := strings.Repeat("x", db.MaxLogLineChars)
	for range 3000 {
		s.append(db.LogLine{Project: "p", Service: "s", Line: line}, time.Time{}, "production", "production")
	}
	if held := len(s.buf) * len(line); held > bufMaxBytes || held < bufMaxBytes/2 {
		t.Fatalf("holds %d bytes, want just under %d", held, bufMaxBytes)
	}
	if s.lost != int64(3000-len(s.buf)) {
		t.Fatalf("counted %d lost lines, want %d", s.lost, 3000-len(s.buf))
	}
}
