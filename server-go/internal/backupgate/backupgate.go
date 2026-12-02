// Package backupgate keeps scheduled backups from all running at once.
// Older addons share one default schedule, so every dump used to start in the
// same second: hundreds of pods, each filling its scratch disk.
//
// A run beyond the limit is suspended before its pod does anything and
// resumed, oldest first, as earlier ones finish. Nothing needs this package to
// work: without a kuso-server to suspend them, runs simply all start.
package backupgate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

const (
	// DefaultLimit is how many backups run at a time (KUSO_BACKUP_MAX_CONCURRENT).
	DefaultLimit = 8

	// AnnQueued marks a Job this package suspended. Only those are resumed.
	AnnQueued = "kuso.sislelabs.com/backup-queued"

	roleSelector = "kuso.sislelabs.com/role in (backup, " + volbackup.RoleBackup + ")"
	tick         = 3 * time.Second
	// youngAge: an older run may have dumped something already, and
	// suspending it would throw that away.
	youngAge = 30 * time.Second
)

// Gate is leader-only. Limit <= 0 only resumes what an earlier limit queued.
type Gate struct {
	Kube   *kube.Client
	Limit  int
	Logger *slog.Logger
	// Busy says why an addon can't be backed up right now, nil when it can;
	// addonop in production.
	Busy func(ctx context.Context, ns, addon string) error

	// checked is when a run's addon was last asked about.
	checked map[types.UID]time.Time
	// jobs replaces the cache in tests.
	jobs func() ([]*batchv1.Job, bool)
	// sent is what this gate patched that the cache may not show yet.
	sent map[string]sentPatch
}

type sentPatch struct {
	suspend bool
	at      time.Time
}

// sentFor bounds how long a patch outranks the cache: a watch that lags
// longer has bigger problems, and somebody else may have changed the Job.
const sentFor = 30 * time.Second

func jobKey(j *batchv1.Job) string { return j.Namespace + "/" + j.Name + "/" + string(j.UID) }

// withSent shows each Job as this gate last patched it until the cache
// catches up, so a run resumed one tick ago counts as running.
func (g *Gate) withSent(jobs []*batchv1.Job, now time.Time) []*batchv1.Job {
	maps.DeleteFunc(g.sent, func(_ string, p sentPatch) bool { return now.Sub(p.at) > sentFor })
	if len(g.sent) == 0 {
		return jobs
	}
	out := make([]*batchv1.Job, len(jobs))
	for i, j := range jobs {
		out[i] = j
		p, ok := g.sent[jobKey(j)]
		if !ok {
			continue
		}
		if (j.Spec.Suspend != nil && *j.Spec.Suspend) == p.suspend {
			delete(g.sent, jobKey(j))
			continue
		}
		c := j.DeepCopy()
		c.Spec.Suspend = &p.suspend
		if p.suspend {
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations[AnnQueued] = now.UTC().Format(time.RFC3339)
		} else {
			delete(c.Annotations, AnnQueued)
			// It had its turn: see resumed.
			c.Status.Conditions = append(c.Status.Conditions, batchv1.JobCondition{Type: batchv1.JobSuspended, Status: "False"})
		}
		out[i] = c
	}
	return out
}

func (g *Gate) Run(ctx context.Context) {
	t := time.NewTicker(tick)
	defer t.Stop()
	for {
		g.sweep(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (g *Gate) sweep(ctx context.Context, now time.Time) {
	sel, err := labels.Parse(roleSelector)
	if err != nil {
		return
	}
	list := g.jobs
	if list == nil {
		list = func() ([]*batchv1.Job, bool) { return g.Kube.Cache.ListJobs("", sel) }
	}
	jobs, ok := list()
	if !ok {
		return
	}
	maps.DeleteFunc(g.checked, func(_ types.UID, at time.Time) bool { return now.Sub(at) > time.Hour })
	jobs = g.withSent(jobs, now)
	suspend, resume := plan(jobs, g.Limit, now, func(j *batchv1.Job) bool { return g.busy(ctx, j, now) })
	for _, j := range suspend {
		g.patch(ctx, j, true, now, fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}},"spec":{"suspend":true}}`, AnnQueued, now.UTC().Format(time.RFC3339)))
	}
	for _, j := range resume {
		g.patch(ctx, j, false, now, fmt.Sprintf(`{"metadata":{"annotations":{%q:null}},"spec":{"suspend":false}}`, AnnQueued))
	}
}

// busyEvery spaces the questions about a run that stays held.
const busyEvery = 30 * time.Second

func (g *Gate) busy(ctx context.Context, j *batchv1.Job, now time.Time) bool {
	o := metav1.GetControllerOf(j)
	if o == nil || o.Kind != "CronJob" {
		return false
	}
	addon, ok := strings.CutSuffix(o.Name, "-backup")
	if !ok || j.Labels["kuso.sislelabs.com/role"] != "backup" {
		return false
	}
	held := j.Spec.Suspend != nil && *j.Spec.Suspend
	// A run let go once stays: an operation it is in the way of is refused.
	if at, ok := g.checked[j.UID]; ok && (!held || now.Sub(at) < busyEvery) {
		return held
	}
	check := g.Busy
	if check == nil {
		check = func(ctx context.Context, ns, addon string) error {
			return addonop.For(g.Kube).Blocked(ctx, ns, addon, addonop.Backup)
		}
	}
	err := check(ctx, j.Namespace, addon)
	if err != nil && !errors.Is(err, addonop.ErrBusy) {
		g.Logger.Warn("backup gate: is the addon busy", "job", j.Namespace+"/"+j.Name, "err", err)
		return held // unknown: leave it as it is
	}
	if g.checked == nil {
		g.checked = map[types.UID]time.Time{}
	}
	g.checked[j.UID] = now
	return err != nil
}

func (g *Gate) patch(ctx context.Context, j *batchv1.Job, suspend bool, now time.Time, body string) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := g.Kube.Clientset.BatchV1().Jobs(j.Namespace).Patch(pctx, j.Name, types.MergePatchType, []byte(body), metav1.PatchOptions{}); err != nil {
		g.Logger.Warn("backup gate", "job", j.Namespace+"/"+j.Name, "err", err)
		return
	}
	if g.sent == nil {
		g.sent = map[string]sentPatch{}
	}
	g.sent[jobKey(j)] = sentPatch{suspend: suspend, at: now}
}

// plan decides which Jobs to suspend and which to resume. Runs somebody asked
// for by hand count against the limit but are never held back.
//
// A scheduled dump is held whatever the limit while its addon is restored or
// its password changed: it would store half of one state as a good backup, or
// fail its login.
func plan(jobs []*batchv1.Job, limit int, now time.Time, busy func(*batchv1.Job) bool) (suspend, resume []*batchv1.Job) {
	var running, queued []*batchv1.Job
	young := func(j *batchv1.Job) bool {
		return scheduled(j) && now.Sub(j.CreationTimestamp.Time) < youngAge && !resumed(j, now)
	}
	for _, j := range jobs {
		switch {
		case j.DeletionTimestamp != nil || finished(j):
		case j.Spec.Suspend != nil && *j.Spec.Suspend:
			if j.Annotations[AnnQueued] != "" && !busy(j) {
				queued = append(queued, j)
			}
		case young(j) && busy(j):
			suspend = append(suspend, j)
		default:
			running = append(running, j)
		}
	}
	if limit <= 0 {
		return suspend, queued
	}
	sort.Slice(running, func(a, b int) bool { return older(running[a], running[b]) })
	sort.Slice(queued, func(a, b int) bool { return older(queued[a], queued[b]) })
	n := len(running)
	for i := len(running) - 1; i >= 0 && n > limit; i-- {
		if j := running[i]; young(j) {
			suspend = append(suspend, j)
			n--
		}
	}
	for i := 0; i < len(queued) && n < limit; i++ {
		resume = append(resume, queued[i])
		n++
	}
	return suspend, resume
}

// resumed: a Job that got its turn keeps it, even when it is still young.
func resumed(j *batchv1.Job, now time.Time) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobSuspended {
			return true
		}
	}
	return j.Status.StartTime != nil && now.Sub(j.Status.StartTime.Time) > youngAge
}

// scheduled: volbackup suspends and resumes a held Job itself, with its
// service stopped in between; making that wait would prolong the outage.
func scheduled(j *batchv1.Job) bool {
	if j.Labels[volbackup.LabelHold] != "" || j.Annotations["cronjob.kubernetes.io/instantiate"] == "manual" {
		return false
	}
	o := metav1.GetControllerOf(j)
	return o != nil && o.Kind == "CronJob"
}

func finished(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == "True" {
			return true
		}
	}
	return false
}

func older(a, b *batchv1.Job) bool {
	if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
		return a.CreationTimestamp.Before(&b.CreationTimestamp)
	}
	return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
}
