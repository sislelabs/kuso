package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"
)

// outboxMsg is a queued message: subject is what the reader takes it to be
// about when it has no project.
type outboxMsg struct {
	channel, typ, project, service, subject string
	extra                                   map[string]string
}

func (m outboxMsg) enqueue(t testing.TB, d *DB) int64 {
	t.Helper()
	p := map[string]any{"type": m.typ}
	if m.project != "" {
		p["project"] = m.project
	}
	if m.service != "" {
		p["service"] = m.service
	}
	if m.extra != nil {
		p["extra"] = m.extra
	}
	b, _ := json.Marshal(p)
	id, err := d.EnqueueOutbox(context.Background(), m.channel, m.typ, b)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// related reports whether two messages must reach the channel in order.
func (m outboxMsg) related(o outboxMsg) bool {
	switch uptime := func(x outboxMsg) bool { return x.typ == "uptime.down" || x.typ == "uptime.recovered" }; {
	case m.channel != o.channel:
		return false
	case uptime(m) && uptime(o) && (m.project == "" || o.project == ""):
		return true
	case m.project != o.project:
		return false
	case m.project != "":
		return m.service == o.service || m.service == "" || o.service == ""
	default:
		return m.subject == o.subject
	}
}

var outboxMsgs = []outboxMsg{
	{typ: "uptime.down", project: "shop"},
	{typ: "uptime.recovered", project: "shop", service: "web"},
	{typ: "uptime.recovered", project: "shop", service: "api"},
	{typ: "uptime.recovered", project: "blog", service: "web"},
	{typ: "uptime.down"},
	{typ: "uptime.recovered"},
	{typ: "build.failed", project: "shop", service: "web"},
	{typ: "build.succeeded", project: "blog", service: "web"},
	{typ: "backup.failed", project: "blog"},
	{typ: "node.unreachable", subject: "n1", extra: map[string]string{"node": "n1"}},
	{typ: "node.recovered", subject: "n1", extra: map[string]string{"node": "n1"}},
	{typ: "node.unreachable", subject: "n2", extra: map[string]string{"node": "n2"}},
	{typ: "platform.unhealthy", subject: "traefik", extra: map[string]string{"component": "traefik"}},
	{typ: "platform.recovered", subject: "traefik", extra: map[string]string{"component": "traefik"}},
	{typ: "ingress.down", subject: "ingress", extra: map[string]string{"source": "traffic stopped"}},
	{typ: "platform.recovered", subject: "ingress", extra: map[string]string{"component": "ingress traffic"}},
	{typ: "alert.engine_degraded", subject: "engine"},
	{typ: "platform.recovered", subject: "engine", extra: map[string]string{"component": "alert engine (rules)"}},
	{typ: "alert.fired", subject: "r1", extra: map[string]string{"rule_id": "r1", "node": "n1"}},
	{typ: "build.failed", subject: "build"},
}

func withoutTurnIndex(t *testing.T, d *DB) {
	t.Helper()
	if _, err := d.Exec(`DROP INDEX "` + outboxTurnIndex + `"`); err != nil {
		t.Fatal(err)
	}
}

// eachOutboxQuery runs f with the index the claim uses and before it is built.
func eachOutboxQuery(t *testing.T, f func(t *testing.T, d *DB)) {
	t.Run("indexed", func(t *testing.T) { f(t, openTestDB(t)) })
	t.Run("before the index is built", func(t *testing.T) {
		d := openTestDB(t)
		withoutTurnIndex(t, d)
		f(t, d)
	})
}

func TestClaimOutboxRow_FailedMessageHoldsBackOnlyRelatedOnes(t *testing.T) {
	t.Parallel()
	eachOutboxQuery(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		// Each next has a channel to itself, so one claim says nothing of another.
		for _, first := range outboxMsgs {
			if _, err := d.Exec(`DELETE FROM "NotificationOutbox"`); err != nil {
				t.Fatal(err)
			}
			for j, next := range outboxMsgs {
				first.channel, next.channel = fmt.Sprint(j), fmt.Sprint(j)
				if err := d.MarkOutboxAttempt(ctx, first.enqueue(t, d), "502", time.Now().Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
				next.enqueue(t, d)
			}
			sent := map[string]bool{}
			for {
				r, err := d.ClaimOutboxRow(ctx)
				if errors.Is(err, ErrNoOutboxRow) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				sent[r.NotificationID] = true
				if err := d.MarkOutboxDelivered(ctx, r.ID); err != nil {
					t.Fatal(err)
				}
			}
			for j, next := range outboxMsgs {
				first.channel, next.channel = "", ""
				if got := sent[fmt.Sprint(j)]; got == first.related(next) {
					t.Errorf("%+v is being retried: %+v sent = %v", first, next, got)
				}
			}
		}
	})
}

// Every claim must be the oldest due message of a free channel with no
// earlier related one waiting, whatever has failed or been put on hold.
func TestClaimOutboxRow_MatchesTheRuleOnRandomBacklogs(t *testing.T) {
	t.Parallel()
	type row struct {
		outboxMsg
		id  int64
		due time.Time
	}
	eachOutboxQuery(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		for seed := range uint64(3) {
			rng := rand.New(rand.NewPCG(seed, 1))
			if _, err := d.Exec(`DELETE FROM "NotificationOutbox"`); err != nil {
				t.Fatal(err)
			}
			var live []*row
			held := map[string]bool{}
			for step := range 100 {
				if step < 40 || rng.IntN(3) == 0 {
					m := outboxMsgs[rng.IntN(len(outboxMsgs))]
					m.channel = []string{"a", "b", "c"}[rng.IntN(3)]
					live = append(live, &row{outboxMsg: m, id: m.enqueue(t, d)})
				}
				want := slices.IndexFunc(live, func(r *row) bool {
					return !held[r.channel] && r.due.IsZero() && !slices.ContainsFunc(live, func(o *row) bool { return o.id < r.id && o.related(r.outboxMsg) })
				})
				got, err := d.ClaimOutboxRow(ctx)
				if errors.Is(err, ErrNoOutboxRow) {
					if want >= 0 {
						t.Fatalf("seed %d step %d: nothing claimed, want %+v", seed, step, live[want])
					}
					for _, r := range live { // time passes
						r.due = time.Time{}
					}
					clear(held)
					if _, err := d.Exec(`UPDATE "NotificationOutbox" SET "nextAttemptAt" = now() - interval '1 second', "holdUntil" = NULL WHERE "deliveredAt" IS NULL`); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if want < 0 || live[want].id != got.ID {
					t.Fatalf("seed %d step %d: claimed %d, want index %d of %d", seed, step, got.ID, want, len(live))
				}
				later := time.Now().Add(time.Hour)
				switch r := live[want]; rng.IntN(6) {
				case 0, 1:
					r.due = later
					err = d.MarkOutboxAttempt(ctx, r.id, "502", later)
				case 2:
					r.due, held[r.channel] = later, true
					err = d.HoldOutboxChannel(ctx, r.id, "429", later)
				default:
					live = slices.Delete(live, want, want+1)
					err = d.MarkOutboxDelivered(ctx, r.id)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

func TestClaimOutboxRow_ConcurrentWorkersClaimEachOnceInOrder(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	msgs := map[int64]outboxMsg{}
	rng := rand.New(rand.NewPCG(1, 2))
	for range 300 {
		m := outboxMsgs[rng.IntN(len(outboxMsgs))]
		m.channel = []string{"a", "b", "c", "d"}[rng.IntN(4)]
		msgs[m.enqueue(t, d)] = m
	}
	var mu sync.Mutex
	var order []int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				r, err := d.ClaimOutboxRow(ctx)
				if errors.Is(err, ErrNoOutboxRow) {
					mu.Lock()
					done := len(order) >= len(msgs)
					mu.Unlock()
					if done {
						return
					}
					time.Sleep(time.Millisecond)
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				order = append(order, r.ID)
				mu.Unlock()
				if err := d.MarkOutboxDelivered(ctx, r.ID); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	if len(order) != len(msgs) {
		t.Fatalf("%d claims of %d messages", len(order), len(msgs))
	}
	for i, id := range order {
		for _, later := range order[i+1:] {
			if later == id {
				t.Errorf("message %d was claimed twice", id)
			}
			if later < id && msgs[later].related(msgs[id]) {
				t.Errorf("message %d went out before %d, which it follows", id, later)
			}
		}
	}
}

// Every claim sorted the whole backlog while holding the lock all replicas
// claim under.
func TestClaimOutboxRow_LeavesTheBacklogUnread(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.Exec(`
		INSERT INTO "NotificationOutbox" ("notificationId", "eventType", "payload")
		SELECT 'ch' || i % 4, 'build.failed', json_build_object('type', 'build.failed', 'project', 'proj' || i % 20, 'service', 'svc' || i % 60, 'body', repeat('x', 400))
		FROM generate_series(1, 10000) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`ANALYZE "NotificationOutbox"`); err != nil {
		t.Fatal(err)
	}
	conn, err := d.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	read := func() (n int64) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRowContext(ctx, `SELECT seq_tup_read + idx_tup_fetch FROM pg_stat_user_tables WHERE relname = 'NotificationOutbox'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	d.SetMaxOpenConns(2) // conn, and one more whose counters are flushed below
	flush := func() {
		if _, err := d.Exec(`SELECT pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	before := read()
	best := time.Hour
	const claims = 10
	for range claims {
		start := time.Now()
		r, err := d.ClaimOutboxRow(ctx)
		if err != nil {
			t.Fatal(err)
		}
		best = min(best, time.Since(start))
		if err := d.MarkOutboxDelivered(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	flush()
	perClaim := (read() - before) / claims
	t.Logf("%d rows read per claim, fastest %v", perClaim, best)
	if perClaim > 1000 {
		t.Errorf("a claim read %d rows of a 10000 row backlog about 60 services", perClaim)
	}
}
