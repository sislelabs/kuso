package handlers

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/backupjobs"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
	"kuso/server/internal/pitr"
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

// pitrRestoreRun is the point-in-time restore that filled cr, which is the
// database's own first start rather than a Job; nil when there was none.
func (h *BackupsHandler) pitrRestoreRun(ctx context.Context, ns string, cr *kube.KusoAddon) (*JobRun, error) {
	res, err := pitr.RestoreStatus(ctx, h.Kube, ns, cr)
	if err != nil || res == nil {
		return nil, err
	}
	run := &JobRun{Name: cr.Spec.RestoreFrom.ID, Kind: "pitr-restore", Trigger: "manual", Message: res.Message,
		Phase: map[string]string{pitr.RestoreRunning: "Running", pitr.RestoreDone: "Succeeded", pitr.RestoreFailed: "Failed"}[res.Phase]}
	if !cr.CreationTimestamp.IsZero() {
		run.StartedAt = cr.CreationTimestamp.UTC().Format(time.RFC3339)
	}
	return run, nil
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
	restored, err := h.pitrRestoreRun(ctx, ns, cr)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if restored != nil {
		runs = append(runs, *restored) // the oldest: it came before everything else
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
	jobs, runs, err := h.addonJobs(ctx, ns, cr.Name)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	for i, run := range runs {
		if run.Name != name {
			continue
		}
		switch run.Phase {
		case "Failed":
			run.Message = backupjobs.Reason(ctx, h.Kube, &jobs[i])
		case "Running":
			if pods, err := h.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + name}); err == nil {
				run.addPodDetail(pods.Items)
			}
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	if cr.Spec.RestoreFrom != nil && cr.Spec.RestoreFrom.ID == name {
		run, err := h.pitrRestoreRun(ctx, ns, cr)
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, run)
		return
	}
	writeErr(w, http.StatusNotFound, "job not found for this addon (finished jobs are removed after a while)")
}
