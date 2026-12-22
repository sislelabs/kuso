package handlers

import (
	"context"
	"maps"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
)

// withCronJobStatus copies the rendered CronJob's run state onto each
// KusoCron's status: lastScheduleTime, lastSuccessfulTime, active and
// lastRun (the newest run the cluster still keeps). The
// KusoCron status is the helm-operator's (conditions + deployedRelease
// only), so without this every cron read null for both times even while
// its Jobs ran. Best-effort: on a list error the crons go out unchanged.
// Returns copies; the input may be informer-cache objects.
func withCronJobStatus(ctx context.Context, k *kube.Client, in []kube.KusoCron) []kube.KusoCron {
	if k == nil || k.Clientset == nil || len(in) == 0 {
		return in
	}
	byNS := map[string]map[string]*batchv1.CronJob{}
	lastRun := map[string]map[string]*batchv1.Job{}
	out := make([]kube.KusoCron, len(in))
	for i := range in {
		out[i] = in[i]
		ns := in[i].Namespace
		jobs, ok := byNS[ns]
		if !ok {
			jobs = map[string]*batchv1.CronJob{}
			for _, cj := range cronJobs(ctx, k, ns) {
				jobs[cj.Name] = cj
			}
			byNS[ns] = jobs
			lastRun[ns] = newestCronRuns(ctx, k, ns)
		}
		cj := jobs[cronJobName(in[i].Name)]
		if cj == nil {
			continue
		}
		st := make(map[string]any, len(in[i].Status)+3)
		maps.Copy(st, in[i].Status)
		if t := cj.Status.LastScheduleTime; t != nil {
			st["lastScheduleTime"] = t.UTC().Format(time.RFC3339)
		}
		if t := cj.Status.LastSuccessfulTime; t != nil {
			st["lastSuccessfulTime"] = t.UTC().Format(time.RFC3339)
		}
		st["active"] = len(cj.Status.Active)
		if j := lastRun[ns][cj.Name]; j != nil {
			st["lastRun"] = jobRun(j)
		}
		out[i].Status = st
	}
	return out
}

// cronJobs lists the CronJobs kuso's crons rendered in ns; nil on an error.
func cronJobs(ctx context.Context, k *kube.Client, ns string) []*batchv1.CronJob {
	sel := labels.SelectorFromSet(labels.Set{"app.kubernetes.io/name": "kusocron"})
	if cached, ok := k.Cache.ListCronJobs(ns, sel); ok {
		return cached
	}
	list, err := k.Clientset.BatchV1().CronJobs(ns).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil {
		return nil
	}
	out := make([]*batchv1.CronJob, len(list.Items))
	for i := range list.Items {
		out[i] = &list.Items[i]
	}
	return out
}

// newestCronRuns maps a CronJob's name to its newest Job.
func newestCronRuns(ctx context.Context, k *kube.Client, ns string) map[string]*batchv1.Job {
	jobs, ok := k.Cache.ListJobs(ns, labels.Everything())
	if !ok {
		list, err := k.Clientset.BatchV1().Jobs(ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil
		}
		for i := range list.Items {
			jobs = append(jobs, &list.Items[i])
		}
	}
	out := map[string]*batchv1.Job{}
	for _, j := range jobs {
		for _, o := range j.OwnerReferences {
			if o.Kind != "CronJob" {
				continue
			}
			if have := out[o.Name]; have == nil || have.CreationTimestamp.Before(&j.CreationTimestamp) {
				out[o.Name] = j
			}
		}
	}
	return out
}

// cronJobName mirrors the kusocron chart's fullname: the release (CR)
// name truncated to 63 chars with a trailing "-" trimmed.
func cronJobName(cr string) string {
	if len(cr) > 63 {
		cr = cr[:63]
	}
	return strings.TrimSuffix(cr, "-")
}
