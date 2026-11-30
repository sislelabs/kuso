package pitr

import (
	"fmt"
	"time"
)

// State of an addon's continuous archiving.
const (
	StateOff       = "off"
	StateStarting  = "starting"
	StateArchiving = "archiving"
	StateBehind    = "behind"
	StateFailed    = "failed"
	StateGap       = "gap"
)

const (
	// BehindAfter: no WAL has landed in the bucket for this long.
	BehindAfter = 15 * time.Minute
	// baseStaleAfter: base backups are daily; two missed ones are a failure.
	baseStaleAfter = 50 * time.Hour
	// firstBaseGrace: how long the first base backup of a big database may
	// take before "starting" counts as a failure.
	firstBaseGrace = 24 * time.Hour
	// gapAlertFor keeps a fresh gap unhealthy long enough to be noticed.
	gapAlertFor = time.Hour
)

// Database is what kube says about the addon's own Postgres.
type Database struct {
	// ReadySince is when the pod last became ready; zero when it isn't. A
	// stopped database writes no WAL, so it can't be behind.
	ReadySince time.Time
}

// Verdict is the judged state.
type Verdict struct {
	State          string
	Detail         string
	LastArchivedAt time.Time
	// Healthy false is what backup health alerts on.
	Healthy bool
}

// Judge decides the state from what actually landed in the bucket. since is
// when archiving was turned on (the archiver Deployment's creation).
func Judge(a *Archive, db Database, since, now time.Time) Verdict {
	v := Verdict{State: StateStarting, Healthy: true}
	var cur *Generation
	for i := range a.Generations {
		if a.Generations[i].ID == a.Current {
			cur = &a.Generations[i]
		}
	}
	if cur != nil {
		v.LastArchivedAt = cur.MarkTime
	}
	if db.ReadySince.IsZero() {
		v.Detail = "the database is not running"
		return v
	}
	// Lag counts from the latest of: data landing, the database coming up,
	// archiving being turned on.
	ref := since
	for _, t := range []time.Time{db.ReadySince, v.LastArchivedAt} {
		if t.After(ref) {
			ref = t
		}
	}
	late := now.Sub(ref) > BehindAfter
	st := a.Status
	if st == nil || cur == nil {
		v.Detail = "waiting for the archiver to start"
		if st != nil && st.Detail != "" {
			v.Detail = st.Detail
		}
		if late {
			v.State, v.Healthy = StateBehind, false
			v.Detail = fmt.Sprintf("nothing archived in the last %s: %s", now.Sub(ref).Round(time.Minute), v.Detail)
		}
		return v
	}
	if late {
		v.State, v.Healthy = StateBehind, false
		v.Detail = fmt.Sprintf("no WAL archived for %s", now.Sub(ref).Round(time.Minute))
		if st.Detail != "" && st.State != StateArchiving {
			v.Detail += ": " + st.Detail
		}
		return v
	}
	v.State, v.Detail = st.State, st.Detail
	if v.State != StateArchiving && v.State != StateStarting && v.State != StateFailed && v.State != StateGap {
		v.State = StateStarting // "waiting": the archiver can't reach the database right now
	}
	started, _ := GenerationStart(cur.ID)
	age := now.Sub(started)
	usable := cur.usable()
	switch {
	case len(usable) == 0 && st.State == StateFailed && age > BehindAfter:
		v.Healthy = false
	case len(usable) == 0 && age > firstBaseGrace:
		v.State, v.Healthy, v.Detail = StateFailed, false, "no base backup has completed in a day: "+st.Detail
	case len(usable) > 0 && now.Sub(usable[len(usable)-1].StopTime) > baseStaleAfter:
		v.State, v.Healthy = StateFailed, false
		v.Detail = "the last base backup is from " + usable[len(usable)-1].StopTime.UTC().Format(time.RFC3339)
		if st.BaseError != "" {
			v.Detail += ": " + st.BaseError
		}
	}
	if cur.Reason != "" && cur.Reason != "enabled" && age < gapAlertFor {
		v.Healthy = false
		gap := "recovery gap at " + started.UTC().Format(time.RFC3339) + ": " + cur.Reason
		if len(usable) == 0 {
			v.State = StateGap
		}
		if v.Detail != "" && v.State != StateGap {
			gap += "; " + v.Detail
		}
		v.Detail = gap
	}
	return v
}
