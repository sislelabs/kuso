package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"kuso/server/internal/db"
)

type outboxState struct {
	attempts      int
	delivered     bool
	lastError     string
	nextAttemptIn time.Duration
}

func readOutboxRow(t *testing.T, d *db.DB, id int64) outboxState {
	t.Helper()
	var st outboxState
	var secs float64
	if err := d.DB.QueryRow(`SELECT "attempts", "deliveredAt" IS NOT NULL, COALESCE("lastError", ''),
		EXTRACT(EPOCH FROM ("nextAttemptAt" - (now() AT TIME ZONE 'UTC')))
		FROM "NotificationOutbox" WHERE id = $1`, id).Scan(&st.attempts, &st.delivered, &st.lastError, &secs); err != nil {
		t.Fatal(err)
	}
	st.nextAttemptIn = time.Duration(secs * float64(time.Second))
	return st
}

func enqueueBuildFailed(t *testing.T, d *db.DB, channel string) int64 {
	t.Helper()
	payload, _ := db.MarshalOutboxPayload(BuildFailed("shop", "web", "abc", "boom"))
	id, err := d.EnqueueOutbox(context.Background(), channel, string(EventBuildFailed), payload)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// LOOP-1: a row whose processing panics must cost an attempt, not the
// worker, so it walks to dead-letter instead of killing every worker.
func TestDrainOne_PanicIsRecoveredAsFailedAttempt(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	ctx := context.Background()
	disp := New(d, quietLogger(), 0)
	disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) {
		panic("renderer hit a nil field")
	}
	id := enqueueBuildFailed(t, d, "chan-x")

	processed, err := disp.drainOne(ctx, func() {})
	if !processed || err != nil {
		t.Fatalf("drainOne = (%v, %v), want (true, nil)", processed, err)
	}
	st := readOutboxRow(t, d, id)
	if st.attempts != 1 || st.lastError != "panic: renderer hit a nil field" {
		t.Fatalf("after panic: %+v, want attempts=1 with the panic as lastError", st)
	}

	if _, err := d.DB.Exec(`UPDATE "NotificationOutbox" SET "attempts" = $1, "nextAttemptAt" = now() - interval '1 hour' WHERE id = $2`,
		db.MaxOutboxAttempts-1, id); err != nil {
		t.Fatal(err)
	}
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	if st := readOutboxRow(t, d, id); st.attempts < db.MaxOutboxAttempts {
		t.Fatalf("poison row not dead-lettered at the cap: %+v", st)
	}
	if _, err := d.ClaimOutboxRow(ctx); !errors.Is(err, db.ErrNoOutboxRow) {
		t.Fatalf("dead-lettered poison row is still claimable: %v", err)
	}
}

// BLD-7: a 4xx that retrying can't fix dead-letters on the first try; a
// 429 pauses the channel as long as the receiver's Retry-After asks and
// costs the message nothing.
func TestDrainOne_UpstreamStatusHandling(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	ctx := context.Background()
	status, retryAfter := http.StatusNotFound, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"Unknown Webhook"}`))
	}))
	defer srv.Close()
	disp := New(d, quietLogger(), 0)
	disp.client = srv.Client()
	disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) {
		return db.Notification{ID: "hook", Enabled: true, Type: "webhook", Config: map[string]any{"url": srv.URL}}, nil
	}

	gone := enqueueBuildFailed(t, d, "hook")
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	if st := readOutboxRow(t, d, gone); st.attempts < db.MaxOutboxAttempts {
		t.Fatalf("404 not dead-lettered at once: %+v", st)
	}

	status, retryAfter = http.StatusTooManyRequests, "120"
	throttled := enqueueBuildFailed(t, d, "hook")
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	st := readOutboxRow(t, d, throttled)
	if st.attempts != 0 || st.nextAttemptIn < 110*time.Second || st.nextAttemptIn > 130*time.Second {
		t.Fatalf("429 Retry-After 120: %+v, want no attempt used and the next in ~120s", st)
	}
	// The whole channel waits, not only the row that was refused.
	enqueueBuildFailed(t, d, "hook")
	if processed, err := disp.drainOne(ctx, func() {}); processed || err != nil {
		t.Fatalf("sent to a paused channel: %v %v", processed, err)
	}
	// It can't wait forever.
	if _, err := d.DB.Exec(`UPDATE "NotificationOutbox" SET "createdAt" = now() - interval '7 hours', "nextAttemptAt" = now(), "holdUntil" = NULL WHERE id = $1`, throttled); err != nil {
		t.Fatal(err)
	}
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	if st := readOutboxRow(t, d, throttled); st.attempts < db.MaxOutboxAttempts {
		t.Fatalf("7h old throttled row kept: %+v", st)
	}
	if _, err := d.DB.Exec(`DELETE FROM "NotificationOutbox"`); err != nil {
		t.Fatal(err)
	}

	status, retryAfter = http.StatusBadGateway, ""
	flaky := enqueueBuildFailed(t, d, "hook")
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	if st := readOutboxRow(t, d, flaky); st.attempts != 1 || st.nextAttemptIn > 10*time.Second {
		t.Fatalf("502: %+v, want one attempt on the normal ladder", st)
	}
}

func TestParseRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Duration{
		"":                              0,
		"3":                             3 * time.Second,
		"1.5":                           1500 * time.Millisecond,
		"-2":                            0,
		"Thu, 19 Nov 2026 12:01:00 GMT": time.Minute,
		"garbage":                       0,
	} {
		if got := parseRetryAfter(in, now); got != want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}

// notify-3: a burst past the receiver's rate limit arrives whole and in
// order.
func TestOutbox_BurstPastRateLimitArrivesInOrder(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	const burst = 40
	var mu sync.Mutex
	var window time.Time
	used := 0
	var got []string
	disp := New(d, quietLogger(), 0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if now := time.Now(); now.Sub(window) >= 500*time.Millisecond {
			window, used = now, 0
		}
		if used++; used > 15 {
			w.Header().Set("Retry-After", "0.3")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var e Event
		_ = json.NewDecoder(r.Body).Decode(&e)
		got = append(got, e.Title)
	}))
	defer srv.Close()
	disp.client = srv.Client()
	disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) {
		return db.Notification{ID: "hook", Enabled: true, Type: "webhook", Config: map[string]any{"url": srv.URL}}, nil
	}
	var want []string
	for i := range burst {
		title := fmt.Sprintf("e%02d", i)
		want = append(want, title)
		payload, _ := db.MarshalOutboxPayload(Event{Type: EventBuildFailed, Title: title, Project: fmt.Sprint("p", i%7)})
		if _, err := d.EnqueueOutbox(t.Context(), "hook", string(EventBuildFailed), payload); err != nil {
			t.Fatal(err)
		}
	}
	disp.StartOutboxWorkers(t.Context(), 0)
	for deadline := time.Now().Add(40 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if n, err := d.CountOutboxPending(t.Context()); err == nil && n == 0 {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, want) {
		t.Fatalf("delivered %d of %d: %v", len(got), burst, got)
	}
}

// notify-11: the recovery waits for the outage message that has to be sent
// again, while other services' messages go out.
func TestOutbox_RecoveryDoesNotOvertakeTheOutage(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	ctx := context.Background()
	fail := true
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		var e Event
		_ = json.NewDecoder(r.Body).Decode(&e)
		got = append(got, e.Title)
	}))
	defer srv.Close()
	disp := New(d, quietLogger(), 0)
	disp.client = srv.Client()
	disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) {
		return db.Notification{ID: "hook", Enabled: true, Type: "webhook", Config: map[string]any{"url": srv.URL}}, nil
	}
	for i, e := range []Event{{Title: "down", Project: "shop", Service: "web"}, {Title: "up", Project: "shop", Service: "web"}, {Title: "other", Project: "shop", Service: "api"}} {
		payload, _ := db.MarshalOutboxPayload(e)
		if _, err := d.EnqueueOutbox(ctx, "hook", "x", payload); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			_, _ = disp.drainOne(ctx, func() {})
			fail = false
		}
	}
	for range 2 {
		_, _ = disp.drainOne(ctx, func() {})
	}
	if _, err := d.DB.Exec(`UPDATE "NotificationOutbox" SET "nextAttemptAt" = now() WHERE "deliveredAt" IS NULL`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		_, _ = disp.drainOne(ctx, func() {})
	}
	if want := []string{"other", "down", "up"}; !slices.Equal(got, want) {
		t.Fatalf("sent %v, want %v", got, want)
	}
}

// notify-12: a shutdown while the receiver answers must not leave the row to
// be sent again.
func TestDrainOne_ShutdownMidSendIsRecorded(t *testing.T) {
	t.Parallel()
	d := openNotifyTestDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		time.Sleep(50 * time.Millisecond)
	}))
	defer srv.Close()
	disp := New(d, quietLogger(), 0)
	disp.client = srv.Client()
	disp.lookupChannelFn = func(context.Context, string) (db.Notification, error) {
		return db.Notification{ID: "hook", Enabled: true, Type: "webhook", Config: map[string]any{"url": srv.URL}}, nil
	}
	enqueueBuildFailed(t, d, "hook")
	if _, err := disp.drainOne(ctx, func() {}); err != nil {
		t.Fatal(err)
	}
	if n, err := d.CountOutboxPending(context.Background()); err != nil || n != 0 {
		t.Fatalf("%d rows still to send (%v)", n, err)
	}
}
