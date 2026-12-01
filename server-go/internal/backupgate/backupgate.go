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
	"fmt"
	"log/slog"
	"sort"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"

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
	jobs, ok := g.Kube.Cache.ListJobs("", sel)
	if !ok {
		return
	}
	suspend, resume := plan(jobs, g.Limit, now)
	for _, j := range suspend {
		g.patch(ctx, j, fmt.Sprintf(`{"metadata":{"annotations":{%q:%q}},"spec":{"suspend":true}}`, AnnQueued, now.UTC().Format(time.RFC3339)))
	}
	for _, j := range resume {
		g.patch(ctx, j, fmt.Sprintf(`{"metadata":{"annotations":{%q:null}},"spec":{"suspend":false}}`, AnnQueued))
	}
}

func (g *Gate) patch(ctx context.Context, j *batchv1.Job, body string) {
	pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := g.Kube.Clientset.BatchV1().Jobs(j.Namespace).Patch(pctx, j.Name, types.MergePatchType, []byte(body), metav1.PatchOptions{}); err != nil {
		g.Logger.Warn("backup gate", "job", j.Namespace+"/"+j.Name, "err", err)
	}
}

// plan decides which Jobs to suspend and which to resume. Runs somebody asked
// for by hand count against the limit but are never held back.
func plan(jobs []*batchv1.Job, limit int, now time.Time) (suspend, resume []*batchv1.Job) {
	var running, queued []*batchv1.Job
	for _, j := range jobs {
		switch {
		case j.DeletionTimestamp != nil || finished(j):
		case j.Spec.Suspend != nil && *j.Spec.Suspend:
			if j.Annotations[AnnQueued] != "" {
				queued = append(queued, j)
			}
		default:
			running = append(running, j)
		}
	}
	if limit <= 0 {
		return nil, queued
	}
	sort.Slice(running, func(a, b int) bool { return older(running[a], running[b]) })
	sort.Slice(queued, func(a, b int) bool { return older(queued[a], queued[b]) })
	n := len(running)
	for i := len(running) - 1; i >= 0 && n > limit; i-- {
		if j := running[i]; scheduled(j) && now.Sub(j.CreationTimestamp.Time) < youngAge && !resumed(j, now) {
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
