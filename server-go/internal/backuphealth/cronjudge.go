package backuphealth

import (
	"fmt"
	"time"

	batchv1 "k8s.io/api/batch/v1"

	"kuso/server/internal/cronsched"
)

// stuckRunAfter flags a backup Job still running this long after it
// started. It matches the late grace: a Forbid-policy CronJob skips every
// run while one is active, so a wedged dump silently costs every night.
const stuckRunAfter = addonBackupLateGrace

type cronVerdict struct {
	lastSuccess time.Time
	problem     string // "" = healthy
	// everSucceeded: some run, a manual one included, has succeeded.
	everSucceeded bool
	// shownSuccess is the newest success of any run, manual included: what
	// "last success" shows. Health still goes by the scheduled ones.
	shownSuccess time.Time
	// failedAfter is the newest failed run, manual included, when it came
	// after every success; zero otherwise.
	failedAfter time.Time
}

// overdue says by how much a run of schedule is late when the last one ended
// at since: one whole cycle plus grace without another. The CronJob's
// lastScheduleTime can't tell, because a run missed by more than
// startingDeadlineSeconds (the server off at night, a stalled controller)
// doesn't move it. Counting from since rather than to the schedule's own
// minute keeps it right when the controller runs in another time zone.
func overdue(schedule string, since, now time.Time, grace time.Duration) (cycle time.Duration, late bool) {
	if since.IsZero() {
		return 0, false
	}
	s, err := cronsched.Parse(schedule)
	if err != nil {
		return 0, false
	}
	cycle = s.MaxGap(since)
	return cycle, cycle > 0 && now.Sub(since) > cycle+grace
}

// isManualRun reports a "backup now" Job (or kubectl create job --from).
func isManualRun(j *batchv1.Job) bool {
	return j.Annotations["cronjob.kubernetes.io/instantiate"] == "manual"
}

func ownedBy(j *batchv1.Job, cj *batchv1.CronJob) bool {
	for _, o := range j.OwnerReferences {
		if o.Kind == "CronJob" && o.Name == cj.Name {
			return true
		}
	}
	return false
}

// judgeCronJob decides an addon backup CronJob's health from its spec,
// status and the Jobs it owns.
//
// The CronJob's own lastSuccessfulTime counts a manual run too, so a "backup
// now" that succeeded would hide every failed scheduled night. Only the
// scheduled Jobs decide; the status field is a fallback once the history
// limit has removed them, and only when no manual run could have set it.
func judgeCronJob(cj *batchv1.CronJob, jobs []batchv1.Job, now time.Time) cronVerdict {
	var scheduled, owned []batchv1.Job
	var manualSuccess time.Time
	var stuck *batchv1.Job
	for i := range jobs {
		j := &jobs[i]
		if !ownedBy(j, cj) {
			continue
		}
		owned = append(owned, *j)
		done := j.Status.Succeeded > 0 || j.Status.Failed > 0 || j.Status.CompletionTime != nil
		if !done && j.Status.StartTime != nil && now.Sub(j.Status.StartTime.Time) > stuckRunAfter {
			if stuck == nil || j.Status.StartTime.Before(stuck.Status.StartTime) {
				stuck = j
			}
		}
		if isManualRun(j) {
			if s, _ := newestTerminalTimes([]batchv1.Job{*j}); s.After(manualSuccess) {
				manualSuccess = s
			}
			continue
		}
		scheduled = append(scheduled, *j)
	}
	success, _ := newestTerminalTimes(scheduled)
	if success.IsZero() && cj.Status.LastSuccessfulTime != nil {
		if fb := cj.Status.LastSuccessfulTime.Time; manualSuccess.IsZero() || fb.After(manualSuccess) {
			success = fb
		}
	}

	v := cronVerdict{lastSuccess: success, everSucceeded: !success.IsZero() || !manualSuccess.IsZero(), shownSuccess: success}
	if manualSuccess.After(v.shownSuccess) {
		v.shownSuccess = manualSuccess
	}
	if _, failed := newestTerminalTimes(owned); failed.After(v.shownSuccess) {
		v.failedAfter = failed
	}
	since := success
	if since.IsZero() {
		since = cj.CreationTimestamp.Time
	}
	cycle, late := overdue(cj.Spec.Schedule, since, now, addonBackupLateGrace)
	switch {
	case cj.Spec.Suspend != nil && *cj.Spec.Suspend:
		v.problem = "backup CronJob is suspended; no scheduled runs happen"
	case stuck != nil:
		v.problem = fmt.Sprintf("backup run %s has been running for %s; while it runs every scheduled run is skipped",
			stuck.Name, now.Sub(stuck.Status.StartTime.Time).Round(time.Minute))
	case cj.Status.LastScheduleTime != nil &&
		now.Sub(cj.Status.LastScheduleTime.Time) > addonBackupLateGrace &&
		success.Before(cj.Status.LastScheduleTime.Time):
		// A run was scheduled and nothing scheduled has succeeded since
		// (the grace absorbs a long dump plus one retry). A never-scheduled
		// CronJob is healthy so far.
		v.problem = "last scheduled run has not succeeded"
	case late:
		what := "no scheduled backup has succeeded since " + success.UTC().Format(time.RFC3339)
		if success.IsZero() {
			what = "no scheduled backup has run since the schedule was set on " + since.UTC().Format(time.RFC3339)
		}
		v.problem = fmt.Sprintf("%s, and one is due every %s; the server was off at that time or the cluster isn't starting CronJobs", what, human(cycle))
	}
	return v
}

func human(d time.Duration) string {
	if d >= 24*time.Hour {
		return fmt.Sprintf("%.3gd", d.Hours()/24)
	}
	return fmt.Sprintf("%.3gh", d.Hours())
}

// staleAfter tolerates one missed run of schedule plus slack; fallback is for
// a schedule that can't be read.
func staleAfter(schedule string, now time.Time, slack, fallback time.Duration) time.Duration {
	s, err := cronsched.Parse(schedule)
	if err != nil {
		return fallback
	}
	if gap := s.MaxGap(now); gap > 0 {
		return 2*gap + slack
	}
	return fallback
}
