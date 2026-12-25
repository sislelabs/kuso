package handlers_test

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"kuso/server/internal/auth"
	"kuso/server/internal/http/handlers"
	"kuso/server/internal/nodemetrics"
	"kuso/server/internal/projectmetrics"
)

// A steady core is 720 core-hours in 30 days, whatever window is asked for
// and however much of it the samplers still hold.
func TestUsageProjection_SteadyUseGivesTheSameMonthForEveryWindow(t *testing.T) {
	d := openHandlerTestDB(t)
	ctx := context.Background()
	for _, q := range []string{
		`TRUNCATE "NodeMetric"`, `TRUNCATE "ProjectMetric"`,
		`INSERT INTO "NodeMetric" ("node","ts","cpuUsedMilli","cpuCapacityMilli","memUsedBytes","memCapacityBytes","diskAvailBytes","diskCapacityBytes")
		 SELECT 'n1', now() - g * interval '5 minutes', 1000, 4000, 10000000000, 16000000000, 1, 2 FROM generate_series(1, 28800) g`,
		`INSERT INTO "ProjectMetric" ("project","ts","cpuMilli","memBytes","podCount")
		 SELECT 'alpha', now() - g * interval '5 minutes', 1000, 10000000000, 1 FROM generate_series(1, 28800) g`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.PruneNodeMetricsOlderThan(ctx, time.Now().Add(-nodemetrics.Retention)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PruneProjectMetricsOlderThan(ctx, time.Now().Add(-projectmetrics.Retention)); err != nil {
		t.Fatal(err)
	}
	h := &handlers.UsageHandler{DB: d}
	get := func(f http.HandlerFunc, days string, out any) {
		t.Helper()
		r := httptest.NewRequest("GET", "/x?days="+days, nil)
		r = r.WithContext(auth.ContextWithClaims(r.Context(), &auth.Claims{UserID: "u", Permissions: []string{string(auth.PermBillingRead)}}))
		w := httptest.NewRecorder()
		f(w, r)
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	for _, days := range []string{"1", "7", "", "30", "90"} {
		var n handlers.UsageResponse
		var p handlers.ProjectUsageResponse
		get(h.Get, days, &n)
		get(h.GetProjects, days, &p)
		for what, got := range map[string]int64{
			"servers":  n.Projected.CPUMilliHours,
			"projects": p.ClusterTotal.CPUMilliHours,
		} {
			if hours := float64(got) / 1000; math.Abs(hours-720) > 2 {
				t.Errorf("days=%q: %s projected to %.1f core-hours, want 720", days, what, hours)
			}
		}
	}
}
