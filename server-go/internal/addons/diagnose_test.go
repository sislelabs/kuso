package addons

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func diagPod(name string, ready bool, age, running time.Duration, restarts int32, now time.Time) *corev1.Pod {
	cond := corev1.ConditionFalse
	if ready {
		cond = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "alpha-db"}, CreationTimestamp: metav1.NewTime(now.Add(-age))},
		Status: corev1.PodStatus{
			Phase:      corev1.PodRunning,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: cond}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "postgres", Ready: ready, RestartCount: restarts,
				State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-running))}},
			}},
		},
	}
}

// M5: a database looping in recovery stayed "Provisioning … starting" for
// as long as its pod was under ten minutes old.
func TestPodStartingIsTimeBound(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, c := range []struct {
		name         string
		age, running time.Duration
		restarts     int32
		wantStarting bool
	}{
		{"first boot", 40 * time.Second, 30 * time.Second, 0, true},
		{"slow image pull", 5 * time.Minute, 10 * time.Second, 0, true},
		{"runs but never ready", 5 * time.Minute, 4 * time.Minute, 0, false},
		{"restarting over and over", 2 * time.Minute, 5 * time.Second, 3, false},
	} {
		if got, _ := podStarting(diagPod("p", false, c.age, c.running, c.restarts, now), now); got != c.wantStarting {
			t.Errorf("%s: starting = %v", c.name, got)
		}
	}
	state, detail := deriveAddonState(addonStateInput{Total: 1, Running: 4 * time.Minute})
	if state != addonStateFailing || !strings.Contains(detail, "4 min") {
		t.Errorf("state = %q %q", state, detail)
	}
}

func diagService(t *testing.T, objs ...runtime.Object) *Service {
	t.Helper()
	s := fakeService(t, seedAddon("alpha", "db", "postgres"))
	s.Kube.Clientset = k8sfake.NewSimpleClientset(objs...)
	return s
}

func TestAddonRestartReplacesOnlyBrokenPods(t *testing.T) {
	t.Parallel()
	now := time.Now()
	job := diagPod("alpha-db-backup", false, time.Minute, 0, 0, now)
	yes := true
	job.OwnerReferences = []metav1.OwnerReference{{Kind: "Job", Name: "b", Controller: &yes}}
	s := diagService(t, diagPod("alpha-db-0", false, time.Hour, time.Hour, 9, now), diagPod("alpha-db-pooler", true, time.Hour, time.Hour, 0, now), job)
	got, err := s.Restart(context.Background(), "alpha", "db")
	if err != nil || len(got) != 1 || got[0] != "alpha-db-0" {
		t.Fatalf("restarted %v, %v", got, err)
	}
	left, _ := s.Kube.Clientset.CoreV1().Pods("kuso").List(context.Background(), metav1.ListOptions{})
	if len(left.Items) != 2 {
		t.Errorf("pods left: %d, want the pooler and the backup job", len(left.Items))
	}
	if _, err := s.Restart(context.Background(), "beta", "db"); err == nil {
		t.Error("another project restarted the addon")
	}
}

func TestAddonRestartRefusesWithoutAWorkload(t *testing.T) {
	t.Parallel()
	s := diagService(t, diagPod("alpha-db-1", true, time.Hour, time.Hour, 0, time.Now()))
	if _, err := s.Restart(context.Background(), "alpha", "db"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v, want ErrInvalid", err)
	}
}

func TestAddonLogsMaskConnectionValues(t *testing.T) {
	t.Parallel()
	s := diagService(t, diagPod("alpha-db-0", false, time.Minute, time.Minute, 2, time.Now()),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso"},
			Data: map[string][]byte{"POSTGRES_PASSWORD": []byte("fake logs"), "POSTGRES_DB": []byte("fake logs")}})
	logs, err := s.Logs(context.Background(), "alpha", "db", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 2 || !logs[0].Previous || logs[1].Previous {
		t.Fatalf("want the previous and the current run, got %+v", logs)
	}
	// The fake clientset's log body is the literal "fake logs".
	for _, l := range logs {
		if len(l.Lines) != 1 || l.Lines[0] != "••••••••" {
			t.Errorf("lines = %v", l.Lines)
		}
	}
}

func TestAddonEventsCoverPodAndWorkload(t *testing.T) {
	t.Parallel()
	s := diagService(t, diagPod("alpha-db-0", false, time.Minute, time.Minute, 0, time.Now()),
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e1", Namespace: "kuso"}, Type: "Warning", Reason: "Unhealthy", Message: "Readiness probe failed",
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "alpha-db-0"}, LastTimestamp: metav1.Now()})
	evs, err := s.Events(context.Background(), "alpha", "db")
	if err != nil || len(evs) == 0 || evs[0].Reason != "Unhealthy" || evs[0].Object != "pod/alpha-db-0" {
		t.Fatalf("events = %+v, %v", evs, err)
	}
}
