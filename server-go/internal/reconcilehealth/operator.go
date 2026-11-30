package reconcilehealth

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
)

const (
	// KindOperatorMemory: the operator is close to its memory limit. Past
	// it the kernel kills it mid-replay, and a replay that never finishes
	// reconciles nothing.
	KindOperatorMemory Kind = "operator_memory"
	// KindOperatorStalled: CRs the operator has not touched long after
	// they were created, so its workers are blocked or it isn't running.
	KindOperatorStalled Kind = "operator_stalled"
	// KindS3InitPending: an S3 addon whose bucket/user setup Job hasn't
	// finished.
	KindS3InitPending Kind = "s3_init_pending"

	operatorNS          = "kuso-operator-system"
	operatorDeploy      = "kuso-operator-controller-manager"
	operatorPodSelector = "control-plane=controller-manager"
	// GOMEMLIMIT is 80% of the limit, so a busy operator may sit there;
	// above this the collector is already failing to hold it.
	operatorMemoryWarnPct = 88
	operatorStallGrace    = 15 * time.Minute
	s3InitGrace           = 10 * time.Minute
	s3InitSelector        = "kuso.sislelabs.com/role=s3-init"
	maxNamesShown         = 5
)

// operatorMemoryIssue needs metrics-server; without it there is nothing to
// compare and the OOM-kill alert (internal/health) is the only signal.
func (s *Scanner) operatorMemoryIssue(ctx context.Context) (Issue, bool) {
	rest := s.Kube.Clientset.Discovery().RESTClient()
	pods, err := s.Kube.Clientset.CoreV1().Pods(operatorNS).List(ctx, metav1.ListOptions{LabelSelector: operatorPodSelector})
	if err != nil || len(pods.Items) == 0 || rest == nil {
		return Issue{}, false
	}
	mctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	raw, err := rest.Get().AbsPath("/apis/metrics.k8s.io/v1beta1/namespaces/" + operatorNS + "/pods").DoRaw(mctx)
	if err != nil {
		return Issue{}, false
	}
	return classifyOperatorMemory(pods.Items, raw)
}

func classifyOperatorMemory(pods []corev1.Pod, podMetrics []byte) (Issue, bool) {
	var m struct {
		Items []struct {
			Metadata   struct{ Name string }
			Containers []struct {
				Name  string
				Usage struct{ Memory string }
			}
		}
	}
	if err := json.Unmarshal(podMetrics, &m); err != nil {
		return Issue{}, false
	}
	limits := map[string]int64{}
	for i := range pods {
		for _, c := range pods[i].Spec.Containers {
			if q, ok := c.Resources.Limits[corev1.ResourceMemory]; ok {
				limits[pods[i].Name+"/"+c.Name] = q.Value()
			}
		}
	}
	for _, it := range m.Items {
		for _, c := range it.Containers {
			limit := limits[it.Metadata.Name+"/"+c.Name]
			used, err := resource.ParseQuantity(c.Usage.Memory)
			if err != nil || limit <= 0 || used.Value()*100 < limit*operatorMemoryWarnPct {
				continue
			}
			return Issue{
				Resource: operatorDeploy, Namespace: operatorNS, Type: platformType,
				Kind: KindOperatorMemory, Severity: SeverityWarning,
				Summary: fmt.Sprintf("The operator uses %d%% of its memory limit", used.Value()*100/limit),
				Detail: fmt.Sprintf("%dMi of %dMi. Its heap grows with the number of helm releases. If the kernel kills it, "+
					"every restart replays the whole fleet, so it can fail the same way again and reconcile nothing.", used.Value()>>20, limit>>20),
				Fix: "Raise the memory limit, and GOMEMLIMIT to 80% of it",
				RunbookCmd: fmt.Sprintf("kubectl -n %s set resources deploy/%s -c manager --limits=memory=%dMi && kubectl -n %s set env deploy/%s -c manager GOMEMLIMIT=%dMiB",
					operatorNS, operatorDeploy, limit*2>>20, operatorNS, operatorDeploy, limit*2*80/100>>20),
			}, true
		}
	}
	return Issue{}, false
}

// untouched reports a CR old enough that the operator must have set a
// condition on it by now.
func untouched(m metav1.ObjectMeta, status map[string]any, now time.Time) bool {
	if m.DeletionTimestamp != nil || m.CreationTimestamp.IsZero() || now.Sub(m.CreationTimestamp.Time) < operatorStallGrace {
		return false
	}
	conds, _ := status["conditions"].([]any)
	return len(conds) == 0
}

func operatorStalledIssue(stalled []string) (Issue, bool) {
	if len(stalled) == 0 {
		return Issue{}, false
	}
	sort.Strings(stalled)
	shown := stalled
	if len(shown) > maxNamesShown {
		shown = shown[:maxNamesShown]
	}
	return Issue{
		Resource: operatorDeploy, Namespace: operatorNS, Type: platformType,
		Kind: KindOperatorStalled, Severity: SeverityCritical,
		Summary: fmt.Sprintf("The operator never reconciled %d resource(s) created over %d minutes ago", len(stalled), int(operatorStallGrace.Minutes())),
		Detail: "Waiting: " + strings.Join(shown, ", ") + more(len(stalled)-len(shown)) +
			". Either the operator isn't running, or its workers are blocked on an earlier release.",
		Fix:        "Check that the operator is running and look for pending pods of other releases; restarting it frees blocked workers",
		RunbookCmd: "kubectl -n " + operatorNS + " rollout restart deploy/" + operatorDeploy,
	}, true
}

func more(n int) string {
	if n <= 0 {
		return ""
	}
	return fmt.Sprintf(" and %d more", n)
}

// s3InitIssues reports S3 addons whose setup Job hasn't completed: apps
// get NoSuchBucket or AccessDenied until it does.
func (s *Scanner) s3InitIssues(ctx context.Context) []Issue {
	sel, err := labels.Parse(s3InitSelector)
	if err != nil {
		return nil
	}
	jobs, ok := s.Kube.Cache.ListJobs("", sel)
	if !ok {
		list, err := s.Kube.Clientset.BatchV1().Jobs("").List(ctx, metav1.ListOptions{LabelSelector: s3InitSelector})
		if err != nil {
			return nil
		}
		for i := range list.Items {
			jobs = append(jobs, &list.Items[i])
		}
	}
	return s3InitPending(jobs, time.Now())
}

func s3InitPending(jobs []*batchv1.Job, now time.Time) []Issue {
	var out []Issue
	for _, j := range jobs {
		if j.Status.CompletionTime != nil || j.DeletionTimestamp != nil || now.Sub(j.CreationTimestamp.Time) < s3InitGrace {
			continue
		}
		addon := j.Labels[kube.LabelPrefix+"addon"]
		out = append(out, Issue{
			Resource: addon, Namespace: j.Namespace, Project: j.Labels[kube.LabelProject],
			Type: "addon", AddonKind: "s3", Kind: KindS3InitPending, Severity: SeverityWarning,
			Summary:    "S3 bucket and user setup hasn't finished",
			Detail:     fmt.Sprintf("Job %s started %s ago and retries until it succeeds. Until then apps may get NoSuchBucket or AccessDenied.", j.Name, now.Sub(j.CreationTimestamp.Time).Round(time.Minute)),
			Fix:        "Read the Job's pod: it is usually unschedulable, can't pull its image, or can't reach MinIO",
			RunbookCmd: fmt.Sprintf("kubectl -n %s describe pod -l job-name=%s", j.Namespace, j.Name),
		})
	}
	return out
}
