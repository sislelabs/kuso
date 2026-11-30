package handlers

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/db"
)

// addonJobs lists the backup, restore and drill Jobs of one addon the
// cluster still keeps, newest first.
func (h *BackupsHandler) addonJobs(ctx context.Context, ns, crName string) ([]batchv1.Job, []JobRun, error) {
	list, err := h.Kube.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, nil, fmt.Errorf("list jobs: %w", err)
	}
	var jobs []batchv1.Job
	for _, j := range list.Items {
		if addonJobKind(&j, crName) != "" {
			jobs = append(jobs, j)
		}
	}
	newestJobsFirst(jobs)
	runs := make([]JobRun, len(jobs))
	for i := range jobs {
		runs[i] = jobRun(&jobs[i])
		runs[i].Kind = addonJobKind(&jobs[i], crName)
		switch {
		case runs[i].Kind != "backup":
			runs[i].Trigger = "manual"
		case preRestoreJobRe.MatchString(runs[i].Name):
			runs[i].Trigger = "pre-restore"
		}
	}
	return jobs, runs, nil
}

// preRestoreJobRe matches the name startPreRestoreSnapshot gives its Job.
var preRestoreJobRe = regexp.MustCompile(`-pre-\d+$`)

// addonJobKind classifies a Job of the addon named crName, "" for any other.
func addonJobKind(j *batchv1.Job, crName string) string {
	for _, o := range j.OwnerReferences {
		if o.Kind == "CronJob" && o.Name == crName+"-backup" {
			return "backup"
		}
	}
	switch j.Labels["kuso.sislelabs.com/role"] {
	case "restore":
		if j.Labels[labelRestoreDest] == crName {
			return "restore"
		}
	case drillRole:
		if j.Labels["kuso.sislelabs.com/addon"] == crName {
			return "drill"
		}
	}
	return ""
}

// ListJobs is GET …/backups/jobs.
func (h *BackupsHandler) ListJobs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := backupCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, chi.URLParam(r, "addon"))
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	_, runs, err := h.addonJobs(ctx, ns, cr.Name)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": runs})
}

// JobStatus is GET …/backups/jobs/{job}: one Job's phase and, when it
// failed, why. The reason comes from the job's log, which can quote rows
// of the dump, so it needs the role that may run a restore.
func (h *BackupsHandler) JobStatus(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := backupCtx(r)
	defer cancel()
	project, name := chi.URLParam(r, "project"), chi.URLParam(r, "job")
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	cr, ns, err := h.ownedAddon(ctx, project, chi.URLParam(r, "addon"))
	if err != nil {
		writeAddonErr(w, err)
		return
	}
	_, runs, err := h.addonJobs(ctx, ns, cr.Name)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	for _, run := range runs {
		if run.Name != name {
			continue
		}
		if run.Phase == "Failed" {
			if why := jobFailureReason(h.drillLog(ctx, ns, name)); why != "" {
				run.Message = why
			}
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	writeErr(w, http.StatusNotFound, "job not found for this addon (finished jobs are removed after a while)")
}

var jobErrorLineRe = regexp.MustCompile(`(?i)error|fail|fatal|mismatch|refus|denied|unreachable|could not|cannot`)

// jobFailureReason picks the lines of a failed job's log that say why, the
// newest few; the log's last line when none does.
func jobFailureReason(log string) string {
	var hits []string
	last := ""
	for _, ln := range strings.Split(log, "\n") {
		if ln = strings.TrimSpace(ln); ln == "" {
			continue
		}
		last = ln
		if jobErrorLineRe.MatchString(ln) {
			hits = append(hits, ln)
		}
	}
	if len(hits) == 0 {
		return last
	}
	if len(hits) > 3 {
		hits = hits[len(hits)-3:]
	}
	return strings.Join(hits, "\n")
}
