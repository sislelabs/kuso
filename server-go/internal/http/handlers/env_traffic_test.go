package handlers

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestErrorRateIsAShareOfTheRequestsThereWere(t *testing.T) {
	t.Parallel()
	q := errorRateQuery("m", "2m")
	if strings.Contains(q, "clamp_min") {
		t.Errorf("dividing by at least 1/s makes 100%% errors at 0.1/s read 10%%: %s", q)
	}
}

// All pods gone: nine 503s from the ingress itself, no counter moved.
func TestUnroutedErrorsWithoutAnyCounter(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-10*time.Minute).Unix() / 30 * 30
	var totals trafficTotals
	req, errs := addUnroutedErrors(nil, nil, &totals, map[int64]int{at: 9}, 30*time.Second, 2*time.Minute)
	if totals.Requests != 9 || totals.Errors != 9 {
		t.Errorf("totals %+v", totals)
	}
	if len(req) == 0 || len(req) != len(errs) {
		t.Fatalf("points %v %v", req, errs)
	}
	for i, p := range errs {
		if p[1] != 1 {
			t.Errorf("share at %v = %v, want 1", p[0], p[1])
		}
		if p[0] < float64(at) {
			t.Errorf("point %v before the requests", req[i])
		}
	}
}

// Errors the counters already have aren't counted twice.
func TestUnroutedErrorsOnTopOfCounters(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-10*time.Minute).Unix() / 30 * 30
	grid := [][2]float64{{float64(at), 1}, {float64(at + 30), 1}}
	share := [][2]float64{{float64(at), 0.05}, {float64(at + 30), 0}}
	totals := trafficTotals{Requests: 160, Errors: 6}
	req, errs := addUnroutedErrors(grid, share, &totals, map[int64]int{at: 6}, 30*time.Second, 2*time.Minute)
	if totals.Requests != 160 || totals.Errors != 6 {
		t.Errorf("totals %+v", totals)
	}
	if req[0][1] != 1 || errs[0][1] != 0.05 {
		t.Errorf("a counted error was added again: %v %v", req[0], errs[0])
	}
	totals = trafficTotals{Requests: 160}
	req, errs = addUnroutedErrors(grid, [][2]float64{{float64(at), 0}, {float64(at + 30), 0}}, &totals, map[int64]int{at: 12}, 30*time.Second, 2*time.Minute)
	if totals.Requests != 172 || totals.Errors != 12 {
		t.Errorf("totals %+v", totals)
	}
	if want := 0.1 / 1.1; math.Abs(errs[0][1]-want) > 1e-9 || math.Abs(req[0][1]-1.1) > 1e-9 {
		t.Errorf("at the 503s: %v %v, want share %v", req[0], errs[0], want)
	}
}
