package handlers

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/audit"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// JobRun is one finished or running Job, as the cron-run and addon-backup
// job endpoints report it.
type JobRun struct {
	Name       string `json:"name"`
	Kind       string `json:"kind,omitempty"`    // addon backup jobs: backup | restore | drill | pitr-restore
	Trigger    string `json:"trigger,omitempty"` // schedule | manual | pre-restore
	Phase      string `json:"phase"`             // Running | Succeeded | Failed
	StartedAt  string `json:"startedAt,omitempty"`
	FinishedAt string `json:"finishedAt,omitempty"`
	Message    string `json:"message,omitempty"`
	ExitCode   *int32 `json:"exitCode,omitempty"`
}

func (h *CronsHandler) mountRuns(r chi.Router) {
	r.Post("/api/projects/{project}/crons/{name}/run", h.Run)
	r.Get("/api/projects/{project}/crons/{name}/runs", h.ListRuns)
	r.Get("/api/projects/{project}/crons/{name}/runs/{run}/logs", h.RunLogs)
	r.Post("/api/projects/{project}/services/{service}/crons/{name}/run", h.Run)
	r.Get("/api/projects/{project}/services/{service}/crons/{name}/runs", h.ListRuns)
	r.Get("/api/projects/{project}/services/{service}/crons/{name}/runs/{run}/logs", h.RunLogs)
}

// cronForRuns resolves the cron of either route shape.
func (h *CronsHandler) cronForRuns(ctx context.Context, r *http.Request) (*kube.KusoCron, error) {
	project, service, name := chi.URLParam(r, "project"), chi.URLParam(r, "service"), chi.URLParam(r, "name")
	if service != "" {
		return h.Svc.Get(ctx, project, service, name)
	}
	return h.Svc.GetProject(ctx, project, name)
}

// Run starts the cron's job now, like `kubectl create job --from=cronjob`.
// It runs only what the cron already runs, so editor is enough.
func (h *CronsHandler) Run(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleEditor) {
		return
	}
	c, err := h.cronForRuns(ctx, r)
	if err != nil {
		h.fail(w, "run cron", err)
		return
	}
	if cronEditPending(c, time.Now()) {
		h.fail(w, "run cron", fmt.Errorf("%w: the cron's last edit isn't set up on the cluster yet, so a run now would use the previous settings; retry in a few seconds", crons.ErrConflict))
		return
	}
	cs := h.Svc.Kube.Clientset
	cj, err := cs.BatchV1().CronJobs(c.Namespace).Get(ctx, cronJobName(c.Name), metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		h.fail(w, "run cron", fmt.Errorf("%w: the cron has not been set up on the cluster yet; try again in a minute", crons.ErrConflict))
		return
	}
	if err != nil {
		h.fail(w, "run cron", fmt.Errorf("get cronjob: %w", err))
		return
	}
	for _, ctr := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers {
		if ctr.Image == "" || strings.HasPrefix(ctr.Image, ":") {
			h.fail(w, "run cron", fmt.Errorf("%w: the service has no built image yet, so there is nothing to run", crons.ErrConflict))
			return
		}
	}
	if cj.Spec.ConcurrencyPolicy != batchv1.AllowConcurrent {
		jobs, err := jobsOwnedBy(ctx, cs, c.Namespace, cj.Name)
		if err != nil {
			h.fail(w, "run cron", err)
			return
		}
		for i := range jobs {
			if !jobFinished(&jobs[i]) {
				h.fail(w, "run cron", fmt.Errorf("%w: run %s is still going and this cron doesn't allow overlapping runs", crons.ErrConflict, jobs[i].Name))
				return
			}
		}
	}
	manual := manualJobFromCronJob(cj, time.Now())
	// One try: whoever started it sees the result and can start it again. A
	// cron the operator hasn't rendered since still says OnFailure.
	manual.Spec.BackoffLimit = new(int32)
	manual.Spec.Template.Spec.RestartPolicy = corev1.RestartPolicyNever
	job, err := cs.BatchV1().Jobs(c.Namespace).Create(ctx, manual, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		h.fail(w, "run cron", fmt.Errorf("%w: a run was started this second already", crons.ErrConflict))
		return
	}
	if err != nil {
		h.fail(w, "run cron", fmt.Errorf("create job: %w", err))
		return
	}
	if h.Audit != nil {
		h.Audit.Log(ctx, audit.Entry{
			User:     auditUser(ctx),
			Severity: "info",
			Action:   "cron.run",
			Pipeline: project,
			App:      chi.URLParam(r, "service"),
			Resource: "kusocron",
			Message:  "ran cron " + c.Name + " by hand, job " + job.Name,
		})
	}
	writeJSON(w, http.StatusAccepted, JobRun{Name: job.Name, Trigger: "manual", Phase: "Running"})
}

// cronEditGrace bounds how long an edit with no operator write after it
// counts as not applied: an edit that renders the same CronJob leaves
// no trace.
const cronEditGrace = 2 * time.Minute

// cronEditPending: kuso-server changed the cron after the operator last
// reconciled it, so its CronJob, which a manual run copies, may still hold
// the previous command, image or variables.
func cronEditPending(c *kube.KusoCron, now time.Time) bool {
	last := func(manager string) time.Time {
		var t time.Time
		for _, mf := range c.ManagedFields {
			if mf.Manager == manager && mf.Time != nil && mf.Time.After(t) {
				t = mf.Time.Time
			}
		}
		return t
	}
	edit := last("kuso-server")
	return edit.After(last("helm-operator")) && now.Sub(edit) < cronEditGrace
}

// ListRuns returns the cron's runs the cluster still keeps (three
// successful and three failed by default), newest first.
func (h *CronsHandler) ListRuns(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project := chi.URLParam(r, "project")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	c, err := h.cronForRuns(ctx, r)
	if err != nil {
		h.fail(w, "list cron runs", err)
		return
	}
	cs := h.Svc.Kube.Clientset
	jobs, err := jobsOwnedBy(ctx, cs, c.Namespace, cronJobName(c.Name))
	if err != nil {
		h.fail(w, "list cron runs", err)
		return
	}
	pods, err := cs.CoreV1().Pods(c.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=kusocron"})
	if err != nil {
		pods = &corev1.PodList{}
	}
	out := make([]JobRun, 0, len(jobs))
	for i := range jobs {
		run := jobRun(&jobs[i])
		run.addPodDetail(pods.Items)
		out = append(out, run)
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

// RunLogs returns the output of one run while its pod exists.
func (h *CronsHandler) RunLogs(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := cronsCtx(r)
	defer cancel()
	project, name := chi.URLParam(r, "project"), chi.URLParam(r, "run")
	if !requireEnvScope(ctx, w, project, h.cronTarget(r)) {
		return
	}
	if !requireProjectAccess(ctx, w, h.DB, project, db.ProjectRoleViewer) {
		return
	}
	c, err := h.cronForRuns(ctx, r)
	if err != nil {
		h.fail(w, "cron run logs", err)
		return
	}
	cs := h.Svc.Kube.Clientset
	jobs, err := jobsOwnedBy(ctx, cs, c.Namespace, cronJobName(c.Name))
	if err != nil {
		h.fail(w, "cron run logs", err)
		return
	}
	var job *batchv1.Job
	for i := range jobs {
		if jobs[i].Name == name {
			job = &jobs[i]
		}
	}
	if job == nil {
		h.fail(w, "cron run logs", fmt.Errorf("%w: run %s (only recent runs are kept; search older output with 'kuso logs search')", crons.ErrNotFound, name))
		return
	}
	lines, _ := strconv.ParseInt(r.URL.Query().Get("lines"), 10, 64)
	if lines <= 0 {
		lines = 200
	}
	run := jobRun(job)
	writeJSON(w, http.StatusOK, map[string]any{
		"run": run, "lines": jobLogLines(ctx, cs, c.Namespace, job.Name, min(lines, 2000)),
	})
}

// jobsOwnedBy lists the Jobs a CronJob owns, scheduled and manual, newest
// first.
func jobsOwnedBy(ctx context.Context, cs kubernetes.Interface, ns, cronJob string) ([]batchv1.Job, error) {
	var out []batchv1.Job
	if err := kube.EachJob(ctx, cs, ns, func(j *batchv1.Job) {
		for _, o := range j.OwnerReferences {
			if o.Kind == "CronJob" && o.Name == cronJob {
				out = append(out, *j)
				break
			}
		}
	}); err != nil {
		return nil, err
	}
	newestJobsFirst(out)
	return out, nil
}

func newestJobsFirst(jobs []batchv1.Job) {
	sort.SliceStable(jobs, func(i, j int) bool {
		return jobs[j].CreationTimestamp.Before(&jobs[i].CreationTimestamp)
	})
}

func jobRun(j *batchv1.Job) JobRun {
	run := JobRun{Name: j.Name, Trigger: "schedule", Phase: drillPhase(j)}
	if j.Annotations["cronjob.kubernetes.io/instantiate"] == "manual" {
		run.Trigger = "manual"
	}
	if t := j.Status.StartTime; t != nil {
		run.StartedAt = t.UTC().Format(time.RFC3339)
	}
	if t := j.Status.CompletionTime; t != nil {
		run.FinishedAt = t.UTC().Format(time.RFC3339)
	}
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			run.Message = c.Message
			if run.FinishedAt == "" {
				run.FinishedAt = c.LastTransitionTime.UTC().Format(time.RFC3339)
			}
		}
	}
	return run
}

// addPodDetail fills the exit code of a failed run's last try and, while it
// is still going, why its container hasn't started.
func (run *JobRun) addPodDetail(pods []corev1.Pod) {
	var mine []*corev1.Pod
	for i := range pods {
		if pods[i].Labels["job-name"] == run.Name {
			mine = append(mine, &pods[i])
		}
	}
	sort.SliceStable(mine, func(i, j int) bool {
		return mine[i].CreationTimestamp.Before(&mine[j].CreationTimestamp)
	})
	if n := len(mine); n > 1 && run.Phase == "Failed" {
		defer func() { run.Message = strings.TrimSpace(fmt.Sprintf("%s (tried %d times)", run.Message, n)) }()
	}
	for _, p := range mine {
		if run.Phase == "Running" {
			for _, c := range p.Status.Conditions {
				if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse && c.Reason != "" {
					run.Message = strings.TrimSpace(c.Reason + " " + c.Message)
				}
			}
			for _, cs := range p.Status.InitContainerStatuses {
				if wt := cs.State.Waiting; wt != nil && wt.Reason != "" && wt.Reason != "PodInitializing" {
					run.Message = strings.TrimSpace(wt.Reason + " " + wt.Message)
				}
			}
		}
		for _, cs := range p.Status.ContainerStatuses {
			if t := cs.State.Terminated; t != nil && run.Phase != "Running" {
				code := t.ExitCode
				run.ExitCode = &code
				switch {
				case run.Phase != "Failed":
				case t.Reason != "" && t.Reason != "Error":
					run.Message = t.Reason
				case strings.Contains(run.Message, "backoff limit"), strings.HasPrefix(run.Message, "the command exited"):
					run.Message = fmt.Sprintf("the command exited with code %d", code)
				}
			}
			if wt := cs.State.Waiting; wt != nil && run.Phase == "Running" && wt.Reason != "" && wt.Reason != "ContainerCreating" && wt.Reason != "PodInitializing" {
				run.Message = strings.TrimSpace(wt.Reason + " " + wt.Message)
			}
		}
	}
}

// jobLogLines reads the newest lines of a Job's pods, oldest pod first; an
// empty list when the pods are gone.
func jobLogLines(ctx context.Context, cs kubernetes.Interface, ns, job string, lines int64) []string {
	out := []string{}
	pods, err := cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil {
		return out
	}
	sort.SliceStable(pods.Items, func(i, j int) bool {
		return pods.Items[i].CreationTimestamp.Before(&pods.Items[j].CreationTimestamp)
	})
	for i := range pods.Items {
		raw, err := cs.CoreV1().Pods(ns).GetLogs(pods.Items[i].Name, &corev1.PodLogOptions{TailLines: &lines}).DoRaw(ctx)
		if err != nil {
			continue
		}
		if text := strings.TrimRight(string(raw), "\n"); text != "" {
			out = append(out, strings.Split(text, "\n")...)
		}
	}
	if int64(len(out)) > lines {
		out = out[int64(len(out))-lines:]
	}
	return out
}
