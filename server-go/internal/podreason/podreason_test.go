package podreason

import (
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestSummarizeScheduling(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"0/1 nodes are available: 1 node(s) had untolerated taint {node.kubernetes.io/disk-pressure: }. preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling.": "The node is low on disk, so the pod can't be scheduled",
		"0/3 nodes are available: 3 Insufficient memory.":                                                                                         "No node has enough unreserved memory for the pod's request",
		"0/2 nodes are available: 2 node(s) didn't match Pod's node affinity/selector.":                                                           "No node matches the placement labels",
		"0/1 nodes are available: 1 node(s) had untolerated taint {dedicated: gpu}.":                                                              "No node accepts the pod (every node is tainted)",
		"0/1 nodes are available: 1 node(s) were unschedulable. preemption: 0/1 nodes are available: 1 Preemption is not helpful for scheduling.": "The node is cordoned, so the pod can't be scheduled",
		"something new from a future scheduler":                                                                                                   "No node can run the pod right now",
	}
	for in, want := range cases {
		if got := SummarizeScheduling(in); got != want {
			t.Errorf("SummarizeScheduling(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSummarizeImagePull(t *testing.T) {
	t.Parallel()
	// The kubelet flips between ErrImagePull (with the registry reason) and
	// ImagePullBackOff (without it) on every retry; the summary must not flip.
	a := Summarize("ErrImagePull", `rpc error: manifest unknown`)
	b := Summarize("ImagePullBackOff", `Back-off pulling image "x"`)
	if a != b {
		t.Errorf("summary flips across retries: %q vs %q", a, b)
	}
	if a == "" {
		t.Error("empty summary")
	}
}

func pod(created time.Time, mut func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", CreationTimestamp: metav1.NewTime(created)}}
	p.Status.Phase = corev1.PodPending
	mut(p)
	return p
}

func TestForPod(t *testing.T) {
	t.Parallel()
	now := time.Now()
	unsched := pod(now.Add(-time.Minute), func(p *corev1.Pod) {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
			Message: "0/1 nodes are available: 1 node(s) had untolerated taint {node.kubernetes.io/disk-pressure: }."}}
	})
	if is := ForPod(unsched, now); is == nil || is.Kind != KindUnschedulable || is.Summary != "The node is low on disk, so the pod can't be scheduled" {
		t.Fatalf("unschedulable: %+v", is)
	}
	// A fresh not-ready pod is starting, not stuck.
	fresh := pod(now.Add(-2*time.Minute), func(*corev1.Pod) {})
	if is := ForPod(fresh, now); is != nil {
		t.Fatalf("fresh pod flagged: %+v", is)
	}
	stalled := pod(now.Add(-14*time.Minute), func(*corev1.Pod) {})
	if is := ForPod(stalled, now); is == nil || is.Kind != KindRolloutStall {
		t.Fatalf("stalled: %+v", is)
	}
	ready := pod(now.Add(-time.Hour), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodRunning
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	})
	if is := ForPod(ready, now); is != nil {
		t.Fatalf("ready pod flagged: %+v", is)
	}
	done := pod(now.Add(-time.Hour), func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded })
	if is := ForPod(done, now); is != nil {
		t.Fatalf("succeeded pod flagged: %+v", is)
	}
	pull := pod(now.Add(-time.Minute), func(p *corev1.Pod) {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}
	})
	if w := Worst([]*corev1.Pod{stalled, pull}, now); w == nil || w.Kind != KindImagePull {
		t.Fatalf("worst: %+v", w)
	}
}

func TestForPodNamesTheVariableWithAMissingSecret(t *testing.T) {
	t.Parallel()
	ref := func(name, secret, key string) corev1.EnvVar {
		return corev1.EnvVar{Name: name, ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: secret}, Key: key}}}
	}
	pod := func(message string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"kuso.sislelabs.com/project": "shop"}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Env: []corev1.EnvVar{
				ref("REF", "shop-nope-conn", "URL"), ref("DATABASE_URL", "shop-db-conn", "DATABASE_URL"), ref("POOL", "shop-db-conn", "POOL"),
			}}}},
			Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
				Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CreateContainerConfigError", Message: message}},
			}}},
		}
	}
	for message, want := range map[string]string{
		`secret "shop-nope-conn" not found`:                       "Variable REF can't be read: nope has no connection secret (shop-nope-conn); no addon has that name, or it isn't ready yet",
		`couldn't find key POOL in Secret kuso-shop/shop-db-conn`: "Variable POOL can't be read: the secret shop-db-conn has no key POOL",
		`secret "shop-db-conn" not found`:                         "Variables DATABASE_URL, POOL can't be read: db has no connection secret (shop-db-conn); no addon has that name, or it isn't ready yet",
		`secret "other" not found`:                                "The secret other doesn't exist",
		`container has runAsNonRoot and image will run as root`:   "The container's configuration is invalid",
	} {
		is := ForPod(pod(message), time.Now())
		if is == nil || is.Kind != KindConfig || is.Summary != want {
			t.Errorf("%s\n got %+v\nwant %s", message, is, want)
		}
	}
}

func TestForPod_NotListening(t *testing.T) {
	t.Parallel()
	now := time.Now()
	pod := func(container string, ran time.Duration, started bool) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-1", CreationTimestamp: metav1.NewTime(now.Add(-ran))},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: container, StartupProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{
				TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromInt32(8080)}}}}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: container, Started: &started, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-ran))}}}}},
		}
	}
	if is := ForPod(pod("app", 3*time.Minute, false), now); is == nil || is.Kind != KindNotListening || !strings.Contains(is.Summary, "port 8080") ||
		!strings.Contains(is.Summary, "--runtime worker") {
		t.Errorf("3 min without an answer: %+v", is)
	}
	if s := (&PortWait{Port: 8080}).Summary(3000); strings.Contains(s, "worker") || !strings.Contains(s, "listens on 3000") {
		t.Errorf("listening on another port is a port fix, not a worker: %q", s)
	}
	if is := ForPod(pod("app", time.Minute, false), now); is != nil {
		t.Errorf("a slow start is not a problem yet: %+v", is)
	}
	if w := NotListening(pod("app", time.Minute, false), now); w == nil || w.Port != 8080 {
		t.Errorf("worth saying after a minute: %+v", w)
	}
	if is := ForPod(pod("app", 3*time.Minute, true), now); is != nil {
		t.Errorf("started: %+v", is)
	}
	if is := ForPod(pod("postgres", 3*time.Minute, false), now); is != nil {
		t.Errorf("an addon's slow start: %+v", is)
	}
	killed := pod("app", 35*time.Second, false)
	killed.Status.ContainerStatuses[0].RestartCount = 1
	killed.Status.ContainerStatuses[0].LastTerminationState.Terminated = &corev1.ContainerStateTerminated{
		StartedAt: metav1.NewTime(now.Add(-6 * time.Minute)), FinishedAt: metav1.NewTime(now.Add(-time.Minute))}
	if is := ForPod(killed, now); is == nil || is.Kind != KindNotListening {
		t.Errorf("killed by the startup probe once: %+v", is)
	}
	killed.Status.ContainerStatuses[0].LastTerminationState.Terminated.StartedAt = metav1.NewTime(now.Add(-70 * time.Second))
	if is := ForPod(killed, now); is != nil {
		t.Errorf("an app that exited by itself: %+v", is)
	}
	if got := (&PortWait{Port: 8080}).Summary(80); !strings.Contains(got, "listens on 80") {
		t.Error(got)
	}
}

func TestForPod_NamesTheNodeThatIsDown(t *testing.T) {
	t.Parallel()
	now := time.Now()
	nodes := []*corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "worker"}, Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
		{Type: corev1.NodeReady, Status: corev1.ConditionUnknown, LastTransitionTime: metav1.NewTime(now.Add(-3 * time.Hour))}}}}}
	SetNodeSource(func() []*corev1.Node { return nodes })
	defer nodeSource.Store(nil)
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-1", CreationTimestamp: metav1.NewTime(now.Add(-4 * time.Hour))}, Spec: corev1.PodSpec{NodeName: "worker"}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if is := ForPod(p, now); is == nil || is.Kind != KindNodeDown || !strings.Contains(is.Summary, "Node worker isn't responding") {
		t.Errorf("%+v", is)
	}
	p.Spec.NodeName = "other"
	if is := ForPod(p, now); is == nil || is.Kind != KindRolloutStall {
		t.Errorf("a pod on an unknown node: %+v", is)
	}
}
