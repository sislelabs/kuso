package db

import (
	"context"
	"time"
)

// SampleTable is a table a sampler adds to every few minutes.
type SampleTable string

const (
	NodeSamples    SampleTable = `"NodeMetric"`
	ProjectSamples SampleTable = `"ProjectMetric"`
)

// NextSampleIn is how long a sampler that just started waits, to carry on
// from the one before it: the cost rollup counts samples as time.
func (d *DB) NextSampleIn(ctx context.Context, table SampleTable, every time.Duration) time.Duration {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var newest time.Time
	if err := d.QueryRowContext(ctx, `SELECT COALESCE(MAX("ts"), 'epoch') FROM `+string(table)).Scan(&newest); err != nil {
		return 0
	}
	return sampleWait(newest, time.Now(), every)
}

func sampleWait(newest, now time.Time, every time.Duration) time.Duration {
	age := now.Sub(newest)
	if age < 0 || age >= every {
		return 0
	}
	return every - age
}
