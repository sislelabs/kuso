package db

import (
	"context"
	"math"
	"testing"
	"time"
)

func TestProjectCost_DaysAndTotals(t *testing.T) {
	t.Parallel()
	d := openTestDB(t)
	ctx := context.Background()
	if _, err := d.ExecContext(ctx, `DELETE FROM "ProjectMetric"`); err != nil {
		t.Fatal(err)
	}
	if none, err := d.ProjectCostRollup(ctx, 7); err != nil || len(none) != 0 || len(ProjectCostTotals(none, 7)) != 0 {
		t.Fatalf("no samples: %v, %v", none, err)
	}
	midnight := time.Now().UTC().Truncate(24 * time.Hour)
	for _, m := range []ProjectMetric{
		{Project: "shop", Ts: midnight.AddDate(0, 0, -9), CPUMilli: 9000}, // before the window
		{Project: "shop", Ts: midnight.AddDate(0, 0, -7), CPUMilli: 5, MemBytes: 1e9},
		{Project: "shop", Ts: midnight.AddDate(0, 0, -6).Add(-time.Microsecond), CPUMilli: 1, MemBytes: 2e9},
		// Two days with nothing, then one of half a milli-hour.
		{Project: "shop", Ts: midnight.AddDate(0, 0, -3), CPUMilli: 6},
		{Project: "blog", Ts: midnight, CPUMilli: 12, MemBytes: 12e9},
	} {
		if err := d.InsertProjectMetric(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	daily, err := d.ProjectCostRollup(ctx, 7)
	if err != nil {
		t.Fatal(err)
	}
	type day struct {
		project string
		ago     int
		cpu     int64
		samples int
	}
	var got []day
	for _, r := range daily {
		got = append(got, day{r.Project, int(midnight.Sub(r.Day.UTC()).Hours() / 24), r.CPUMilliHours, r.SampleCount})
	}
	want := []day{{"shop", 7, 0, 2}, {"shop", 3, 0, 1}, {"blog", 0, 1, 1}}
	if len(got) != len(want) {
		t.Fatalf("days = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("day %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	// 12 milli-samples are one milli-hour, though each day alone rounds
	// to none; equal totals sort by name.
	totals := ProjectCostTotals(daily, 7)
	if len(totals) != 2 || totals[0].Project != "blog" || totals[1].Project != "shop" ||
		totals[1].CPUMilliHours != 1 || math.Abs(totals[1].MemGBHours-0.25) > 1e-9 || totals[0].Days != 7 {
		t.Errorf("totals = %+v", totals)
	}
}
