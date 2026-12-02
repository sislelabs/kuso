package updater

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

// A second StartUpdate while an updater Job was still running started a
// second Job rolling the same deployments.
func TestStartUpdate_RefusesWhileUpdateRunning(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"app.kubernetes.io/managed-by": "kuso-server"}
	cs := fake.NewSimpleClientset(
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "kuso-update-1", Namespace: "kuso", Labels: labels},
			Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}, Succeeded: 1}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "kuso-update-2", Namespace: "kuso", Labels: labels},
			Status: batchv1.JobStatus{Active: 1}},
	)
	s := &Service{Kube: &kube.Client{Clientset: cs}, Namespace: "kuso"}
	_, err := s.StartUpdate(context.Background(), "v9.9.9")
	if err == nil || !strings.Contains(err.Error(), "kuso-update-2") {
		t.Fatalf("err = %v, want refusal naming the running job", err)
	}
}

// CON-13: two replicas whose running-update checks both came back empty.
func TestStartUpdate_TwoReplicasStartOneJob(t *testing.T) {
	a, cs := pinnedService(t, "v0.32.4", "v0.33.0")
	b, _ := pinnedService(t, "v0.32.4", "v0.33.0")
	b.Kube = a.Kube
	kubetest.Strict(cs)
	// The manifest download sits between the check and the Job create.
	inner, raced := a.client.Transport, false
	a.client.Transport = rtFunc(func(r *http.Request) (*http.Response, error) {
		if !raced {
			raced = true
			if _, err := b.StartUpdate(context.Background(), "v0.33.0"); err != nil {
				t.Errorf("first replica: %v", err)
			}
			if err := b.writeStatus(context.Background(), UpdateStatus{Phase: "applying"}); err != nil {
				t.Error(err)
			}
			time.Sleep(1100 * time.Millisecond) // past the old name's 1s granularity
		}
		return inner.RoundTrip(r)
	})
	if _, err := a.StartUpdate(context.Background(), "v0.33.0"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("second replica err = %v, want a refusal", err)
	}
	jobs, err := cs.BatchV1().Jobs("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil || len(jobs.Items) != 1 {
		t.Fatalf("updater jobs = %d (%v), want 1", len(jobs.Items), err)
	}
	if st, _ := a.Status(context.Background()); st.Phase != "applying" {
		t.Errorf("the refused start overwrote the running update's phase: %q", st.Phase)
	}
}

// A finished update must not block the next one's name.
func TestStartUpdate_RunsAgainAfterFinishedJob(t *testing.T) {
	s, cs := pinnedService(t, "v0.32.4", "v0.33.0")
	first, err := s.StartUpdate(context.Background(), "v0.33.0")
	if err != nil {
		t.Fatal(err)
	}
	j := createdJob(t, cs, first)
	j.Status.Failed = 1
	if _, err := cs.BatchV1().Jobs("kuso").UpdateStatus(context.Background(), j, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := s.StartUpdate(context.Background(), "v0.33.0")
	if err != nil || second == first {
		t.Fatalf("second start = %q, %v (first %q)", second, err, first)
	}
}
