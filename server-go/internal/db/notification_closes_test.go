package db

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"
)

// feedRow is a row of the feed, written age ago.
type feedRow struct {
	typ, sev, project, service, body string
	extra                            map[string]string
	age                              time.Duration
}

// openRows writes rows in order (ids 1, 2, ...) and returns the ids that
// need attention, oldest first.
func openRows(t *testing.T, d *DB, rows []feedRow) []int64 {
	t.Helper()
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `TRUNCATE "NotificationEvent" RESTART IDENTITY`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		extra := ""
		if len(r.extra) > 0 {
			b, _ := json.Marshal(r.extra)
			extra = string(b)
		}
		if _, err := d.ExecContext(ctx, `INSERT INTO "NotificationEvent" ("type","title","body","severity","project","service","extra","createdAt") VALUES ($1,'t',$2,$3,$4,$5,$6,$7)`,
			r.typ, r.body, r.sev, r.project, r.service, extra, time.Now().Add(-r.age)); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.ListAttentionNotificationEvents(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, e := range list {
		ids[e.ID] = true
	}
	return slices.Sorted(maps.Keys(ids))
}

func TestNotificationAttention_ClosesWhatNothingClosed(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	const day = 24 * time.Hour
	down := func(extra map[string]string, body string) feedRow {
		return feedRow{typ: "uptime.down", sev: "error", project: "shop", body: body, extra: extra}
	}
	up := func(service string, extra map[string]string) feedRow {
		return feedRow{typ: "uptime.recovered", sev: "info", project: "shop", service: service, extra: extra}
	}
	both := map[string]string{"services": "api,web"}
	previewFailed := func(age time.Duration) feedRow {
		return feedRow{typ: "build.failed", sev: "warn", project: "shop", service: "web", extra: map[string]string{"env": "preview-pr-7"}, age: age}
	}
	hookFailed := func(age time.Duration) feedRow {
		return feedRow{typ: "build.failed", sev: "error", age: age}
	}
	runFailed := func(age time.Duration, extra map[string]string) feedRow {
		return feedRow{typ: "run.failed", sev: "error", project: "shop", service: "web", extra: extra, age: age}
	}
	for _, tc := range []struct {
		name string
		rows []feedRow
		open []int64
	}{
		{"two down, one back", []feedRow{down(both, ""), up("web", nil)}, []int64{1}},
		{"two down, both back one at a time", []feedRow{down(both, ""), up("web", nil), up("api", nil)}, nil},
		{"two down, back together", []feedRow{down(both, ""), up("", both)}, nil},
		{"two down, another service back", []feedRow{down(both, ""), up("web", nil), up("db", nil)}, []int64{1}},
		{"two down, one of another project back", []feedRow{down(both, ""), up("web", nil), {typ: "uptime.recovered", sev: "info", project: "blog", service: "api"}}, []int64{1}},
		{"two down again after one was back", []feedRow{up("web", nil), down(both, ""), up("api", nil)}, []int64{2}},
		{"v0.58.0 row, both back", []feedRow{down(nil, "• web · https://web.test: timed out\n• api · https://api.test: 502"), up("web", nil), up("api", nil)}, nil},
		{"v0.58.0 row, one back", []feedRow{down(nil, "• web · https://web.test: timed out\n• api · https://api.test: 502"), up("api", nil)}, []int64{1}},

		{"named by a later row", []feedRow{previewFailed(0), previewFailed(0), {typ: "preview.reclaimed", sev: "info", project: "shop", extra: map[string]string{"closes": "1"}}}, []int64{2}},
		{"production deploy leaves a preview failure", []feedRow{previewFailed(0), {typ: "build.succeeded", sev: "info", project: "shop", service: "web", extra: map[string]string{"env": "production"}}}, []int64{1}},
		{"preview failures by age", []feedRow{previewFailed(15 * day), previewFailed(13 * day)}, []int64{2}},
		{"production failure stays", []feedRow{{typ: "build.failed", sev: "error", project: "shop", service: "web", extra: map[string]string{"env": "production"}, age: 30 * day}}, []int64{1}},

		{"webhook failures by age", []feedRow{hookFailed(8 * day), hookFailed(6 * day)}, []int64{2}},
		{"webhook failure, delivery handled", []feedRow{hookFailed(0), {typ: "build.succeeded", sev: "info", extra: map[string]string{"closes": "1"}}}, nil},
		{"webhook failure, someone's deploy", []feedRow{hookFailed(0), {typ: "build.succeeded", sev: "info", project: "shop", service: "web"}}, []int64{1}},

		{"run failures by age", []feedRow{runFailed(15*day, nil), runFailed(13*day, nil)}, []int64{2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := openRows(t, d, tc.rows); !slices.Equal(got, tc.open) {
				t.Errorf("open = %v, want %v", got, tc.open)
			}
		})
	}
}
