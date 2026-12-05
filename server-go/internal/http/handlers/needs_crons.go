package handlers

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
	"kuso/server/internal/needs"
	"kuso/server/internal/notify"
)

// cronFailStreak is how many runs in a row must fail before a cron is
// listed: one failure is in the feed already, a streak means it is broken.
// The cluster keeps three failed runs per cron by default, so a cron set to
// keep fewer never reaches it.
const cronFailStreak = 3

const cronLabel = "kuso.sislelabs.com/cron"

// needsCrons lists crons whose last cronFailStreak finished runs failed.
func (h *ProjectsHandler) needsCrons() ([]needs.Item, error) {
	if h.Kube == nil || h.Kube.Cache == nil {
		return nil, nil
	}
	sel, err := labels.Parse(cronLabel)
	if err != nil {
		return nil, err
	}
	jobs, ok := h.Kube.Cache.ListJobs("", sel)
	if !ok {
		return nil, errors.New("job cache not synced")
	}
	return cronStreakItems(jobs), nil
}

func jobCondition(j *batchv1.Job, t batchv1.JobConditionType) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == t && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func cronStreakItems(jobs []*batchv1.Job) []needs.Item {
	byCron := map[string][]*batchv1.Job{}
	for _, j := range jobs {
		if j.Labels[cronLabel] == "" || j.Labels[kube.LabelProject] == "" {
			continue
		}
		if !jobCondition(j, batchv1.JobFailed) && !jobCondition(j, batchv1.JobComplete) {
			continue
		}
		k := j.Namespace + "/" + j.Labels[cronLabel]
		byCron[k] = append(byCron[k], j)
	}
	var out []needs.Item
	for _, runs := range byCron {
		sort.Slice(runs, func(i, k int) bool { return runs[k].CreationTimestamp.Before(&runs[i].CreationTimestamp) })
		streak := 0
		for _, j := range runs {
			if !jobCondition(j, batchv1.JobFailed) {
				break
			}
			streak++
		}
		if streak < cronFailStreak {
			continue
		}
		newest, oldest := runs[0], runs[streak-1]
		// Older failed runs are deleted as new ones fail, so the episode is
		// the last success the streak follows.
		episode := ""
		if streak < len(runs) {
			episode = runs[streak].Name
		}
		project, cr := newest.Labels[kube.LabelProject], newest.Labels[cronLabel]
		svc := newest.Labels[kube.LabelService]
		if svc == "unknown" {
			svc = ""
		}
		svcShort := strings.TrimPrefix(svc, project+"-")
		link := "/projects/" + project
		name, ref := strings.TrimPrefix(cr, project+"-"), project
		if svcShort != "" {
			name = strings.TrimPrefix(name, svcShort+"-")
			ref += " " + svcShort
			link = notify.ServiceLink(project, svcShort, "crons", "")
		}
		ref += " " + name
		out = append(out, needs.Item{
			ID:   needs.ID(needs.KindCronFailing, project, svcShort, name),
			Kind: needs.KindCronFailing, Severity: needs.Medium,
			Project: project, Service: svcShort, Since: timePtr(oldest.CreationTimestamp.Time), Episode: episode,
			Title:  fmt.Sprintf("Cron %s has failed its last %d runs", name, streak),
			Cause:  "Every run since " + oldest.CreationTimestamp.UTC().Format("2006-01-02 15:04 UTC") + " ended in an error.",
			Impact: "Whatever it does on schedule is not getting done.",
			Fixes: []needs.Fix{
				needs.CommandFix("See the runs", "kuso cron runs "+ref, link),
			},
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}
