package verdict

import (
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPodHealth(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) metav1.Time { return metav1.NewTime(since.Add(d)) }
	node := func(name string, created, changed time.Duration, st corev1.ConditionStatus) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: at(created)},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st, LastTransitionTime: at(changed)}}}}
	}
	// pod served before since; it ended once at ended unless reason is empty.
	pod := func(on string, isReady bool, reason string, exit int32, ended time.Duration) *corev1.Pod {
		st := corev1.ConditionFalse
		if isReady {
			st = corev1.ConditionTrue
		}
		cs := corev1.ContainerStatus{Name: "app"}
		if reason != "" {
			cs.LastTerminationState.Terminated = &corev1.ContainerStateTerminated{Reason: reason, ExitCode: exit, FinishedAt: at(ended)}
		}
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: at(-time.Minute)}, Spec: corev1.PodSpec{NodeName: on},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: st}}, ContainerStatuses: []corev1.ContainerStatus{cs}}}
	}
	steady := node("n1", -time.Hour, -time.Hour, corev1.ConditionTrue)
	rebooted := node("n1", -time.Hour, time.Minute, corev1.ConditionTrue)
	for name, c := range map[string]struct {
		pod  *corev1.Pod
		node *corev1.Node
		want Health
	}{
		"serving":                          {pod("n1", true, "", 0, 0), steady, Health{}},
		"app exits":                        {pod("n1", true, "Error", 1, 30*time.Second), steady, Health{Restarts: 1}},
		"app exits 255":                    {pod("n1", true, "Error", 255, 30*time.Second), steady, Health{Restarts: 1}},
		"liveness kill":                    {pod("n1", true, "Error", 137, 30*time.Second), steady, Health{Restarts: 1}},
		"out of memory":                    {pod("n1", true, "OOMKilled", 137, 30*time.Second), steady, Health{Restarts: 1}},
		"stops being ready":                {pod("n1", false, "", 0, 0), steady, Health{NotReady: 1}},
		"ended before it served":           {pod("n1", true, "Error", 1, -time.Second), steady, Health{}},
		"lost, node never seen NotReady":   {pod("n1", true, "Unknown", 255, 30*time.Second), steady, Health{NodeRestarted: true}},
		"stopped by a reboot":              {pod("n1", true, "Error", 143, 30*time.Second), rebooted, Health{NodeRestarted: true}},
		"fails while the node comes back":  {pod("n1", true, "Error", 1, 70*time.Second), rebooted, Health{NodeRestarted: true}},
		"crashes long after the reboot":    {pod("n1", true, "Error", 1, 7*time.Minute), rebooted, Health{Restarts: 1}},
		"crashed before the reboot":        {pod("n1", true, "Error", 1, 30*time.Second), rebooted, Health{Restarts: 1}},
		"out of memory around a reboot":    {pod("n1", true, "OOMKilled", 137, 30*time.Second), rebooted, Health{Restarts: 1}},
		"not ready on a node that is down": {pod("n1", false, "", 0, 0), node("n1", -time.Hour, time.Minute, corev1.ConditionFalse), Health{NodeRestarted: true}},
		"another node rebooted":            {pod("n2", true, "Error", 143, 30*time.Second), rebooted, Health{Restarts: 1}},
		"node that just joined":            {pod("n1", true, "Error", 1, 70*time.Second), node("n1", time.Second, time.Minute, corev1.ConditionTrue), Health{Restarts: 1}},
	} {
		if got := PodHealth([]*corev1.Pod{c.pod}, []*corev1.Node{c.node}, since); got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
}
