// Package forecast fits a straight line through usage samples and says
// when a disk or memory limit will be reached at that rate. A number and a
// date, not a chart.
package forecast

import (
	"math"
	"time"
)

// Sample is one reading of how much of a capacity is used.
type Sample struct {
	At   time.Time
	Used float64
}

const (
	// MinSamples and MinSpan keep a burst of readings over a few minutes
	// from predicting anything.
	MinSamples = 6
	MinSpan    = 12 * time.Hour
	// Horizon: a "full" date further out than this is not worth a word.
	Horizon = 90 * 24 * time.Hour
	// AlertWithin is when a forecast becomes an alert.
	AlertWithin = 7 * 24 * time.Hour
)

// Result is what a fit says about one capacity.
type Result struct {
	// Used and Capacity are the latest reading.
	Used     float64 `json:"used"`
	Capacity float64 `json:"capacity"`
	// PerDay is the fitted growth per day; negative when shrinking.
	PerDay float64 `json:"perDay"`
	// FullAt is when the line reaches Capacity, nil when it never does
	// within Horizon (or the data can't tell).
	FullAt *time.Time `json:"fullAt,omitempty"`
	// Days until FullAt, rounded down; -1 without FullAt.
	Days int `json:"days"`
	// Enough is false when there were too few samples to fit.
	Enough bool `json:"enough"`
}

// Fit runs a least-squares line through samples (any order) and projects
// when used reaches capacity.
func Fit(samples []Sample, capacity float64, now time.Time) Result {
	res := Result{Capacity: capacity, Days: -1}
	if len(samples) == 0 {
		return res
	}
	first, last := samples[0], samples[0]
	for _, s := range samples {
		if s.At.Before(first.At) {
			first = s
		}
		if s.At.After(last.At) {
			last = s
		}
	}
	res.Used = last.Used
	if len(samples) < MinSamples || last.At.Sub(first.At) < MinSpan || capacity <= 0 {
		return res
	}
	res.Enough = true
	var n, sx, sy, sxx, sxy float64
	for _, s := range samples {
		x := s.At.Sub(first.At).Hours() / 24
		n++
		sx += x
		sy += s.Used
		sxx += x * x
		sxy += x * s.Used
	}
	den := n*sxx - sx*sx
	if den == 0 {
		return res
	}
	slope := (n*sxy - sx*sy) / den
	res.PerDay = slope
	if slope <= 0 {
		return res
	}
	intercept := (sy - slope*sx) / n
	xNow := now.Sub(first.At).Hours() / 24
	fitNow := intercept + slope*xNow
	// Start from the higher of the fit and the reading: a jump the line
	// smooths over is still used space.
	from := math.Max(fitNow, res.Used)
	days := (capacity - from) / slope
	if days < 0 {
		days = 0
	}
	// Checked as a float: a nearly flat line is further out than a Duration
	// can hold, and converting that gives a date in the past on amd64.
	if days > Horizon.Hours()/24 {
		return res
	}
	at := now.Add(time.Duration(days * 24 * float64(time.Hour))).UTC()
	res.FullAt = &at
	res.Days = int(days)
	return res
}
