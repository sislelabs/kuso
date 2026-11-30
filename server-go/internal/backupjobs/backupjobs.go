// Package backupjobs follows the one-off Jobs that back up, restore and test
// an addon or a service volume: why one failed, and telling someone.
// Scheduled backups are judged by backuphealth, point-in-time restores by
// pitr.Watcher.
package backupjobs

import (
	"context"
	"regexp"
	"sort"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

const (
	roleLabel   = "kuso.sislelabs.com/role"
	addonLabel  = "kuso.sislelabs.com/addon"
	manualAnn   = "cronjob.kubernetes.io/instantiate"
	roleRestore = "restore"
	roleDrill   = "restore-drill"
)

// Run is what a Job does and to what.
type Run struct {
	// Kind: backup | restore | drill.
	Kind    string
	Project string
	// Addon, or Env and Volume.
	Addon  string
	Env    string
	Volume string
}

// Of classifies a Job someone asked for; false for a scheduled run and for
// every other Job.
func Of(j *batchv1.Job) (Run, bool) {
	r := Run{Project: j.Labels[kube.LabelProject]}
	switch j.Labels[roleLabel] {
	case roleRestore:
		r.Kind, r.Addon = "restore", j.Labels[addonLabel]
	case roleDrill:
		r.Kind, r.Addon = "drill", j.Labels[addonLabel]
	case volbackup.RoleRestore:
		r.Kind, r.Env, r.Volume = "restore", j.Labels[volbackup.LabelEnv], j.Labels[volbackup.LabelVolume]
	case volbackup.RoleBackup:
		if j.Labels[volbackup.LabelKind] != "manual" {
			return Run{}, false
		}
		r.Kind, r.Env, r.Volume = "backup", j.Labels[volbackup.LabelEnv], j.Labels[volbackup.LabelVolume]
	default:
		tpl := j.Spec.Template.Labels
		if j.Annotations[manualAnn] != "manual" || tpl[roleLabel] != "backup" {
			return Run{}, false
		}
		r.Kind, r.Project, r.Addon = "backup", tpl[kube.LabelProject], tpl[addonLabel]
	}
	return r, r.Project != "" && (r.Addon != "" || r.Volume != "")
}

// Failed reports whether j ended in failure.
func Failed(j *batchv1.Job) bool { return ended(j) == batchv1.JobFailed }

func ended(j *batchv1.Job) batchv1.JobConditionType {
	for _, c := range j.Status.Conditions {
		if c.Status == corev1.ConditionTrue && (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) {
			return c.Type
		}
	}
	return ""
}

// ReasonAnnotation keeps why a Job failed for as long as the Job is there;
// its pods and their logs can be gone within seconds. It can quote rows of a
// dump, so it is only for those who may restore one.
const ReasonAnnotation = "kuso.sislelabs.com/failure-reason"

const maxReason = 2000

// Reason says why a failed Job failed, "" when nothing is known.
func Reason(ctx context.Context, kc *kube.Client, j *batchv1.Job) string {
	if r := j.Annotations[ReasonAnnotation]; r != "" {
		return r
	}
	why := podReason(ctx, kc, j)
	if why == "" {
		for _, c := range j.Status.Conditions {
			if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
				why = c.Message
			}
		}
	}
	if len(why) > maxReason {
		why = why[len(why)-maxReason:]
	}
	return why
}

// podReason reads the log of the container that failed, whichever of the
// pod's it was: an init container takes the pre-restore snapshot or fetches
// the dump.
func podReason(ctx context.Context, kc *kube.Client, j *batchv1.Job) string {
	pods, err := kc.Clientset.CoreV1().Pods(j.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + j.Name})
	if err != nil {
		return ""
	}
	list := pods.Items
	sort.Slice(list, func(a, b int) bool { return list[b].CreationTimestamp.Before(&list[a].CreationTimestamp) })
	for i := range list {
		st := list[i].Status
		for _, cs := range append(append([]corev1.ContainerStatus{}, st.InitContainerStatuses...), st.ContainerStatuses...) {
			t := cs.State.Terminated
			if t == nil {
				t = cs.LastTerminationState.Terminated
			}
			if t != nil && t.ExitCode != 0 {
				if why := FromLog(tail(ctx, kc, &list[i], cs.Name)); why != "" {
					if t.Reason == "OOMKilled" {
						why = "out of memory; last output: " + why
					}
					return why
				}
				return strings.TrimSpace(cs.Name + " ended with " + t.Reason + " " + t.Message)
			}
			if w := cs.State.Waiting; w != nil && w.Reason != "" && w.Reason != "PodInitializing" && w.Reason != "ContainerCreating" {
				return strings.TrimSpace(w.Reason + " " + w.Message)
			}
		}
		if st.Message != "" {
			return strings.TrimSpace(st.Reason + " " + st.Message)
		}
	}
	return ""
}

func tail(ctx context.Context, kc *kube.Client, p *corev1.Pod, container string) string {
	n := int64(200)
	raw, err := kc.Clientset.CoreV1().Pods(p.Namespace).GetLogs(p.Name, &corev1.PodLogOptions{Container: container, TailLines: &n}).DoRaw(ctx)
	if err != nil {
		return ""
	}
	return string(raw)
}

var errorLineRe = regexp.MustCompile(`(?i)error|fail|fatal|mismatch|refus|denied|unreachable|could not|cannot`)

// FromLog picks the lines of a failed job's log that say why: the script's
// own last "ERROR: " line, else the newest few that look like an error, else
// the last line.
func FromLog(log string) string {
	var hits []string
	last, own := "", ""
	for _, ln := range strings.Split(log, "\n") {
		if ln = strings.TrimSpace(ln); ln == "" {
			continue
		}
		last = ln
		if msg, ok := strings.CutPrefix(ln, "ERROR: "); ok {
			own = strings.TrimSpace(msg)
		}
		if errorLineRe.MatchString(ln) {
			hits = append(hits, ln)
		}
	}
	if own != "" {
		return own
	}
	if len(hits) == 0 {
		return last
	}
	if len(hits) > 3 {
		hits = hits[len(hits)-3:]
	}
	return strings.Join(hits, "\n")
}

var (
	detailRe = regexp.MustCompile(`(?m)^\s*(?:psql:\S+ )?(?:DETAIL|CONTEXT|LINE \d+|HINT|STATEMENT|QUERY):.*\n?`)
	braceRe  = regexp.MustCompile(`\{[^}]*\}`)
	quotedRe = regexp.MustCompile(`"[^"]*"|'[^']*'`)
)

// Public is a reason without what the database quoted from its rows, for
// readers who may not see the data.
func Public(reason string) string {
	reason = detailRe.ReplaceAllString(reason, "")
	reason = quotedRe.ReplaceAllString(braceRe.ReplaceAllString(reason, "{…}"), `"…"`)
	return strings.TrimSpace(reason)
}
