package pkgupdates

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

// slogDiscard returns a logger that drops output, for tests that only
// assert on cluster state.
func slogDiscard() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func TestBuildApplyJob(t *testing.T) {
	t.Parallel()
	w := &Watcher{}

	// allowReboot=false → ALLOW_REBOOT env "false", pinned to node,
	// privileged, reuses the probe SA.
	j := w.buildApplyJob("server2", "apt", false)
	if j.Name != "kuso-pkg-apply-server2" || j.Namespace != "kuso" {
		t.Errorf("job meta: %s/%s", j.Namespace, j.Name)
	}
	pod := j.Spec.Template.Spec
	if img := pod.Containers[0].Image; !strings.Contains(img, "@sha256:") {
		t.Errorf("privileged job runs %s, want it pinned by digest", img)
	}
	if pod.NodeName != "server2" {
		t.Errorf("not pinned to node: %q", pod.NodeName)
	}
	if !pod.HostPID {
		t.Error("hostPID must be true (nsenter host)")
	}
	if pod.ServiceAccountName != "kuso-pkg-probe" {
		t.Errorf("SA = %q, want kuso-pkg-probe", pod.ServiceAccountName)
	}
	c := pod.Containers[0]
	if c.SecurityContext == nil || c.SecurityContext.Privileged == nil || !*c.SecurityContext.Privileged {
		t.Error("container must be privileged")
	}
	if envVal(c.Env, "ALLOW_REBOOT") != "false" || envVal(c.Env, "PKG_MGR") != "apt" {
		t.Errorf("env: ALLOW_REBOOT=%q PKG_MGR=%q", envVal(c.Env, "ALLOW_REBOOT"), envVal(c.Env, "PKG_MGR"))
	}

	// allowReboot=true → ALLOW_REBOOT "true".
	if envVal(w.buildApplyJob("n", "apt", true).Spec.Template.Spec.Containers[0].Env, "ALLOW_REBOOT") != "true" {
		t.Error("allowReboot=true should set ALLOW_REBOOT=true")
	}
}

func envVal(env []corev1.EnvVar, k string) string {
	for _, e := range env {
		if e.Name == k {
			return e.Value
		}
	}
	return ""
}

func TestAnotherNodeRebooting(t *testing.T) {
	t.Parallel()
	mkNode := func(name string, ann map[string]string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: ann},
		}
	}
	applyState := func(phase string) map[string]string {
		return map[string]string{ApplyStateAnnotation: `{"phase":"` + phase + `","at":"","log":""}`}
	}

	cases := []struct {
		name   string
		nodes  []*corev1.Node
		except string
		want   string // expected busy node name, "" = none
	}{
		{
			name:   "no other node busy",
			nodes:  []*corev1.Node{mkNode("a", nil), mkNode("b", nil)},
			except: "a",
			want:   "",
		},
		{
			name: "other node carries our cordon marker",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", map[string]string{CordonAnnotation: "true"}),
			},
			except: "a",
			want:   "b",
		},
		{
			name: "other node draining",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", applyState("draining")),
			},
			except: "a",
			want:   "b",
		},
		{
			name: "other node rebooting",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", applyState("rebooting")),
			},
			except: "a",
			want:   "b",
		},
		{
			// Regression: settling must count as busy. Node b is back +
			// uncordoned but its reboot-stranded singletons are still
			// rescheduling; starting node a's drain now risks evicting the
			// last healthy replica of a service mid-reschedule on b.
			name: "other node settling",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", applyState("settling")),
			},
			except: "a",
			want:   "b",
		},
		{
			name: "other node running (apply job in flight)",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", applyState("running")),
			},
			except: "a",
			want:   "b",
		},
		{
			name: "the excepted node itself being busy does not count",
			nodes: []*corev1.Node{
				mkNode("a", map[string]string{CordonAnnotation: "true"}),
				mkNode("b", nil),
			},
			except: "a",
			want:   "",
		},
		{
			name: "a done node is not busy",
			nodes: []*corev1.Node{
				mkNode("a", nil),
				mkNode("b", applyState("done")),
			},
			except: "a",
			want:   "",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			objs := make([]runtime.Object, 0, len(c.nodes))
			for _, n := range c.nodes {
				objs = append(objs, n)
			}
			w := &Watcher{Kube: &kube.Client{Clientset: kubefake.NewSimpleClientset(objs...)}}
			got, err := w.anotherNodeRebooting(context.Background(), c.except)
			if err != nil {
				t.Fatalf("anotherNodeRebooting: %v", err)
			}
			if got != c.want {
				t.Errorf("busy node = %q, want %q", got, c.want)
			}
		})
	}
}

func TestRescheduleStrandedPods(t *testing.T) {
	t.Parallel()
	mkPod := func(name string, phase corev1.PodPhase, node string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"},
			Spec:       corev1.PodSpec{NodeName: node},
			Status:     corev1.PodStatus{Phase: phase},
		}
	}
	objs := []runtime.Object{
		mkPod("stranded", corev1.PodUnknown, "worker"), // should be deleted
		mkPod("healthy", corev1.PodRunning, "worker"),  // should survive
		mkPod("pending", corev1.PodPending, "worker"),  // should survive
	}
	cs := kubefake.NewSimpleClientset(objs...)
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	w.rescheduleStrandedPods(context.Background(), "worker", slogDiscard())

	remaining, err := cs.CoreV1().Pods("kuso").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("list pods: %v", err)
	}
	got := map[string]bool{}
	for _, p := range remaining.Items {
		got[p.Name] = true
	}
	if got["stranded"] {
		t.Error("Unknown-phase pod should have been force-deleted")
	}
	if !got["healthy"] || !got["pending"] {
		t.Error("Running/Pending pods must not be touched")
	}
}

func TestReconcileRebootsUncordonsAndSweeps(t *testing.T) {
	t.Parallel()
	readyNode := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker",
			Annotations: map[string]string{
				CordonAnnotation:     "true",
				BootIDAnnotation:     "boot-before",
				ApplyStateAnnotation: `{"phase":"rebooting","at":"","log":""}`,
			},
		},
		Spec: corev1.NodeSpec{Unschedulable: true},
		Status: corev1.NodeStatus{
			NodeInfo: corev1.NodeSystemInfo{BootID: "boot-after"},
			Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			}},
	}
	strandedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pooler", Namespace: "kuso"},
		Spec:       corev1.PodSpec{NodeName: "worker"},
		Status:     corev1.PodStatus{Phase: corev1.PodUnknown},
	}
	cs := kubefake.NewSimpleClientset(readyNode, strandedPod)
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	w.reconcileReboots(context.Background(), slogDiscard())

	n, err := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get node: %v", err)
	}
	if n.Spec.Unschedulable {
		t.Error("node should have been uncordoned after reboot")
	}
	if n.Annotations[CordonAnnotation] != "" {
		t.Errorf("cordon marker should be cleared, got %q", n.Annotations[CordonAnnotation])
	}
	if _, err := cs.CoreV1().Pods("kuso").Get(context.Background(), "pooler", metav1.GetOptions{}); err == nil {
		t.Error("stranded pooler pod should have been force-deleted")
	}
}

// TestReconcileRebootsSweepsLateStrandedPod covers the gap that stranded
// refiner-db-pooler on server2: a pod can flip to Unknown AFTER the node
// returns Ready, so the finalize must keep sweeping (via the `settling`
// phase) rather than declaring done on the first pass.
func TestReconcileRebootsSweepsLateStrandedPod(t *testing.T) {
	t.Parallel()
	nowRFC := func() string { return time.Now().UTC().Format(time.RFC3339) }
	readyNode := func() *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "server2",
				Annotations: map[string]string{
					CordonAnnotation:     "true",
					BootIDAnnotation:     "boot-before",
					ApplyStateAnnotation: `{"phase":"rebooting","at":"` + nowRFC() + `","log":""}`,
				},
			},
			Spec: corev1.NodeSpec{Unschedulable: true},
			Status: corev1.NodeStatus{
				NodeInfo: corev1.NodeSystemInfo{BootID: "boot-after"},
				Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
				}},
		}
	}
	cs := kubefake.NewSimpleClientset(readyNode())
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}

	// Pass 1: node just back, no Unknown pods yet. Must uncordon and enter
	// `settling` (NOT done) so it keeps watching.
	w.reconcileReboots(context.Background(), slogDiscard())
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "server2", metav1.GetOptions{})
	if n.Spec.Unschedulable {
		t.Fatal("pass 1: node should be uncordoned")
	}
	if got := parseApplyState(n.Annotations[ApplyStateAnnotation]).Phase; got != "settling" {
		t.Fatalf("pass 1: phase = %q, want settling (must not go straight to done)", got)
	}

	// A pod NOW strands in Unknown (late), the way refiner-db-pooler did.
	_, _ = cs.CoreV1().Pods("kuso").Create(context.Background(), &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pooler", Namespace: "kuso"},
		Spec:       corev1.PodSpec{NodeName: "server2"},
		Status:     corev1.PodStatus{Phase: corev1.PodUnknown},
	}, metav1.CreateOptions{})

	// Pass 2: still in `settling`, so the sweep must run and delete it.
	w.reconcileReboots(context.Background(), slogDiscard())
	if _, err := cs.CoreV1().Pods("kuso").Get(context.Background(), "pooler", metav1.GetOptions{}); err == nil {
		t.Error("pass 2: late-stranded pod should have been swept during settling")
	}
}

// TestReconcileRebootsSkipsNodeMidApply covers the P1 bug: Apply() stamps
// our cordon marker UP FRONT (before the Job's apt/drain runs), so a node
// in phase=running or =draining is a healthy, cordoned, Ready node that is
// STILL doing the apply work. The 15s finalize tick must NOT uncordon it,
// clear the marker, or stomp its phase — that would let scheduling resume
// and drop the phase toward done while apt/drain is mid-flight.
func TestReconcileRebootsSkipsNodeMidApply(t *testing.T) {
	t.Parallel()
	mkNode := func(phase string) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name: "worker",
				Annotations: map[string]string{
					CordonAnnotation:     "true", // stamped up-front by Apply()
					ApplyStateAnnotation: `{"phase":"` + phase + `","at":"` + time.Now().UTC().Format(time.RFC3339) + `","log":""}`,
				},
			},
			// Cordoned (unschedulable) + Ready: exactly the mid-apply state.
			Spec: corev1.NodeSpec{Unschedulable: true},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			}},
		}
	}

	for _, phase := range []string{"running", "draining"} {
		t.Run(phase, func(t *testing.T) {
			// The Job is still active: the apply is genuinely in flight.
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: applyJobName("worker"), Namespace: "kuso"}}
			cs := kubefake.NewSimpleClientset(mkNode(phase), job)
			w := &Watcher{Kube: &kube.Client{Clientset: cs}}
			w.reconcileReboots(context.Background(), slogDiscard())

			n, err := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
			if err != nil {
				t.Fatalf("get node: %v", err)
			}
			if !n.Spec.Unschedulable {
				t.Errorf("phase=%s: node was uncordoned mid-apply (must stay cordoned)", phase)
			}
			if n.Annotations[CordonAnnotation] != "true" {
				t.Errorf("phase=%s: cordon marker was cleared mid-apply", phase)
			}
			if got := parseApplyState(n.Annotations[ApplyStateAnnotation]).Phase; got != phase {
				t.Errorf("phase=%s: apply-state was stomped to %q mid-apply", phase, got)
			}
		})
	}
}

// TestReconcileFailsStalledApply is the RL-1 regression: an apply whose
// Job can no longer report (failed, stuck pulling its image, or gone)
// used to leave the node phase=running + cordoned forever, and
// anotherNodeRebooting then refused every other node's apply.
func TestReconcileFailsStalledApply(t *testing.T) {
	t.Parallel()
	const node = "worker"
	stamp := func(ago time.Duration) string {
		return time.Now().Add(-ago).UTC().Format(time.RFC3339)
	}
	mkNode := func(phase, at string, ours bool) *corev1.Node {
		ann := map[string]string{
			ApplyStateAnnotation: `{"phase":"` + phase + `","at":"` + at + `","log":""}`,
		}
		if ours {
			ann[CordonAnnotation] = "true"
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: node, Annotations: ann},
			Spec:       corev1.NodeSpec{Unschedulable: true},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
			}},
		}
	}
	jobMeta := metav1.ObjectMeta{Name: applyJobName(node), Namespace: "kuso"}
	failedJob := &batchv1.Job{ObjectMeta: jobMeta, Status: batchv1.JobStatus{
		Failed: 1,
		Conditions: []batchv1.JobCondition{{
			Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded",
		}},
	}}
	activeJob := &batchv1.Job{ObjectMeta: jobMeta, Status: batchv1.JobStatus{Active: 1}}
	pullingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: applyJobName(node) + "-abcde", Namespace: "kuso",
			Labels: map[string]string{"job-name": applyJobName(node)},
		},
		Status: corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{
			Name:  "apply",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "pull alpine:3.20"}},
		}}},
	}

	cases := []struct {
		name         string
		objs         []runtime.Object
		wantPhase    string
		wantCordoned bool // expected Spec.Unschedulable after reconcile
	}{
		{"job failed, our cordon", []runtime.Object{mkNode("running", stamp(time.Minute), true), failedJob}, "failed", false},
		{"draining, job failed", []runtime.Object{mkNode("draining", stamp(time.Minute), true), failedJob}, "failed", false},
		{"image pull stuck", []runtime.Object{mkNode("running", stamp(10*time.Minute), true), activeJob, pullingPod}, "failed", false},
		{"image pull, inside grace", []runtime.Object{mkNode("running", stamp(time.Minute), true), activeJob, pullingPod}, "running", true},
		{"job gone", []runtime.Object{mkNode("running", stamp(10*time.Minute), true)}, "failed", false},
		{"job not created yet", []runtime.Object{mkNode("running", stamp(10*time.Second), true)}, "running", true},
		// Not our cordon (operator's, or a no-reboot apply): mark failed
		// but leave scheduling alone.
		{"job failed, foreign cordon", []runtime.Object{mkNode("running", stamp(time.Minute), false), failedJob}, "failed", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := kubefake.NewSimpleClientset(tc.objs...)
			w := &Watcher{Kube: &kube.Client{Clientset: cs}}
			w.reconcileReboots(context.Background(), slogDiscard())

			n, err := cs.CoreV1().Nodes().Get(context.Background(), node, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			st := parseApplyState(n.Annotations[ApplyStateAnnotation])
			if st.Phase != tc.wantPhase {
				t.Errorf("phase = %q (%s), want %q", st.Phase, st.Log, tc.wantPhase)
			}
			if n.Spec.Unschedulable != tc.wantCordoned {
				t.Errorf("unschedulable = %v, want %v", n.Spec.Unschedulable, tc.wantCordoned)
			}
			if tc.wantPhase != "failed" {
				return
			}
			if n.Annotations[CordonAnnotation] == "true" {
				t.Error("cordon marker left on a failed apply")
			}
			if _, err := cs.BatchV1().Jobs("kuso").Get(context.Background(), applyJobName(node), metav1.GetOptions{}); err == nil {
				t.Error("stalled apply Job not deleted")
			}
			// The whole point: other nodes can apply again.
			if busy, err := w.anotherNodeRebooting(context.Background(), "other"); err != nil || busy != "" {
				t.Errorf("anotherNodeRebooting = %q, %v; want unblocked", busy, err)
			}
		})
	}
}

// LOOP-10: two reboot-applies racing on different nodes (another replica,
// or a CLI loop) both passed the list-then-cordon check. The cordon is
// now re-checked after stamping, and the loser backs out cleanly.
func TestApplyBacksOutWhenAnotherNodeStartedConcurrently(t *testing.T) {
	t.Parallel()
	upd := map[string]string{Annotation: `{"count":3,"pkgMgr":"apt"}`}
	a := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: upd}}
	b := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "b", Annotations: map[string]string{Annotation: upd[Annotation]}}}
	cs := kubefake.NewSimpleClientset(a, b)
	// The instant node a is cordoned, node b's apply (elsewhere) has
	// stamped itself running: the window the old check could not see.
	cs.PrependReactor("patch", "nodes", func(act k8stesting.Action) (bool, runtime.Object, error) {
		p := act.(k8stesting.PatchAction)
		if p.GetName() == "a" && strings.Contains(string(p.GetPatch()), `"unschedulable":true`) {
			obj, _ := cs.Tracker().Get(corev1.SchemeGroupVersion.WithResource("nodes"), "", "b")
			bn := obj.(*corev1.Node).DeepCopy()
			bn.Annotations[ApplyStateAnnotation] = `{"phase":"running","at":"","log":""}`
			_ = cs.Tracker().Update(corev1.SchemeGroupVersion.WithResource("nodes"), bn, "")
		}
		return false, nil, nil
	})
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	err := w.Apply(context.Background(), "a", true)
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("Apply = %v, want ErrAlreadyRunning", err)
	}
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "a", metav1.GetOptions{})
	if n.Spec.Unschedulable || n.Annotations[CordonAnnotation] != "" {
		t.Error("node a must be uncordoned after backing out")
	}
	if _, err := cs.BatchV1().Jobs("kuso").Get(context.Background(), applyJobName("a"), metav1.GetOptions{}); err == nil {
		t.Error("no apply Job may be created after backing out")
	}
}

// LOOP-02: a script that ended in failed (or done without a reboot) left
// our up-front cordon behind. The finalize tick must lift it but keep the
// script's phase + reason — never rewrite it to settling/done.
func TestReconcileRebootsKeepsTerminalPhase(t *testing.T) {
	t.Parallel()
	old := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	for _, phase := range []string{"failed", "done"} {
		t.Run(phase, func(t *testing.T) {
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name: "worker",
					Annotations: map[string]string{
						CordonAnnotation:     "true",
						ApplyStateAnnotation: `{"phase":"` + phase + `","at":"` + old + `","log":"apt upgrade failed: held"}`,
					},
				},
				Spec: corev1.NodeSpec{Unschedulable: true},
				Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
				}},
			}
			cs := kubefake.NewSimpleClientset(node)
			w := &Watcher{Kube: &kube.Client{Clientset: cs}}
			for i := 0; i < 3; i++ {
				w.reconcileReboots(context.Background(), slogDiscard())
			}
			n, _ := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
			if n.Spec.Unschedulable || n.Annotations[CordonAnnotation] != "" {
				t.Error("our cordon should be lifted once the apply ended")
			}
			st := parseApplyState(n.Annotations[ApplyStateAnnotation])
			if st.Phase != phase || st.Log != "apt upgrade failed: held" {
				t.Errorf("apply-state rewritten to %+v, want phase %q with the original log", st, phase)
			}
		})
	}
}

// SCL-1: the kubelet keeps reporting Ready for ~40s after the Job runs
// `systemctl reboot`, so a Ready node in phase=rebooting is not evidence of
// a finished reboot. Finalize only once the bootID changed (or, without a
// recorded bootID, once Ready flipped after the rebooting stamp); after
// rebootEvidenceTimeout give up and leave the node cordoned.
func TestReconcileRebootsWaitsForRealReboot(t *testing.T) {
	t.Parallel()
	mk := func(at time.Time, recordedBoot, liveBoot string, readySince time.Time) *corev1.Node {
		ann := map[string]string{
			CordonAnnotation:     "true",
			ApplyStateAnnotation: `{"phase":"rebooting","at":"` + at.UTC().Format(time.RFC3339) + `","log":""}`,
		}
		if recordedBoot != "" {
			ann[BootIDAnnotation] = recordedBoot
		}
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "worker", Annotations: ann},
			Spec:       corev1.NodeSpec{Unschedulable: true},
			Status: corev1.NodeStatus{
				NodeInfo: corev1.NodeSystemInfo{BootID: liveBoot},
				Conditions: []corev1.NodeCondition{{
					Type: corev1.NodeReady, Status: corev1.ConditionTrue,
					LastTransitionTime: metav1.NewTime(readySince),
				}},
			},
		}
	}
	now := time.Now()
	longAgo := now.Add(-24 * time.Hour)
	cases := []struct {
		name          string
		node          *corev1.Node
		wantPhase     string
		wantCordoned  bool
		wantOurMarker bool
	}{
		{"same bootID, not down yet", mk(now.Add(-15*time.Second), "b1", "b1", longAgo), "rebooting", true, true},
		{"bootID changed", mk(now.Add(-2*time.Minute), "b1", "b2", now.Add(-time.Minute)), "settling", false, false},
		{"no recorded bootID, Ready never flipped", mk(now.Add(-15*time.Second), "", "b1", longAgo), "rebooting", true, true},
		{"no recorded bootID, Ready flipped after stamp", mk(now.Add(-2*time.Minute), "", "b1", now.Add(-time.Minute)), "settling", false, false},
		{"no reboot past the timeout", mk(now.Add(-rebootEvidenceTimeout-time.Minute), "b1", "b1", longAgo), "failed", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cs := kubefake.NewSimpleClientset(tc.node)
			w := &Watcher{Kube: &kube.Client{Clientset: cs}}
			w.reconcileReboots(context.Background(), slogDiscard())
			n, _ := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
			if got := parseApplyState(n.Annotations[ApplyStateAnnotation]).Phase; got != tc.wantPhase {
				t.Errorf("phase = %q, want %q", got, tc.wantPhase)
			}
			if n.Spec.Unschedulable != tc.wantCordoned {
				t.Errorf("unschedulable = %v, want %v", n.Spec.Unschedulable, tc.wantCordoned)
			}
			if (n.Annotations[CordonAnnotation] == "true") != tc.wantOurMarker {
				t.Errorf("cordon marker = %q, want ours=%v", n.Annotations[CordonAnnotation], tc.wantOurMarker)
			}
		})
	}
}

// A reboot that took longer than the settle window must still pass through
// settling: the window is measured from the rebooting stamp on that first
// pass, which used to send a slow reboot straight to done.
func TestReconcileRebootsSlowRebootStillSettles(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339)
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "worker", Annotations: map[string]string{
			CordonAnnotation:     "true",
			BootIDAnnotation:     "b1",
			ApplyStateAnnotation: `{"phase":"rebooting","at":"` + at + `","log":""}`,
		}},
		Spec: corev1.NodeSpec{Unschedulable: true},
		Status: corev1.NodeStatus{
			NodeInfo:   corev1.NodeSystemInfo{BootID: "b2"},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
		},
	}
	cs := kubefake.NewSimpleClientset(node)
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	w.reconcileReboots(context.Background(), slogDiscard())
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
	if got := parseApplyState(n.Annotations[ApplyStateAnnotation]).Phase; got != "settling" {
		t.Errorf("phase = %q, want settling", got)
	}
}

// Apply records the pre-reboot bootID alongside the cordon.
func TestApplyRecordsBootID(t *testing.T) {
	t.Parallel()
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: map[string]string{Annotation: `{"count":3,"pkgMgr":"apt"}`}},
		Status:     corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{BootID: "boot-1"}},
	}
	cs := kubefake.NewSimpleClientset(node)
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	if err := w.Apply(context.Background(), "a", true); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "a", metav1.GetOptions{})
	if n.Annotations[BootIDAnnotation] != "boot-1" {
		t.Errorf("boot-id annotation = %q, want boot-1", n.Annotations[BootIDAnnotation])
	}
}

// The drain must never evict the apply pod itself: it runs on the node
// being drained, and evicting it killed the apply before the reboot.
func TestDrainPodsFilterSkipsSelf(t *testing.T) {
	t.Parallel()
	testsh.SkipUnderRace(t)
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("jq not installed")
	}
	pods := `{"items":[
	  {"metadata":{"namespace":"kuso-a","name":"web","ownerReferences":[{"kind":"ReplicaSet"}]},"status":{"phase":"Running"}},
	  {"metadata":{"namespace":"kuso","name":"kuso-pkg-apply-n1-abcde","ownerReferences":[{"kind":"Job"}]},"status":{"phase":"Running"}},
	  {"metadata":{"namespace":"kube-system","name":"svclb","ownerReferences":[{"kind":"DaemonSet"}]},"status":{"phase":"Running"}},
	  {"metadata":{"namespace":"kuso","name":"done-job","ownerReferences":[{"kind":"Job"}]},"status":{"phase":"Succeeded"}}
	]}`
	cmd := exec.Command(jq, "-r", "--arg", "self", "kuso/kuso-pkg-apply-n1-abcde", drainPodsFilter)
	cmd.Stdin = strings.NewReader(pods)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("jq: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "kuso-a/web" {
		t.Errorf("drain set = %q, want only kuso-a/web", got)
	}
}

// A reboot would leave a restore, upgrade copy or migration half done.
func TestApplyRefusesARebootUnderADataJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: map[string]string{Annotation: `{"count":3,"pkgMgr":"apt"}`}}}
	cs := kubefake.NewSimpleClientset(node, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "kuso-shop", Labels: map[string]string{"kuso.sislelabs.com/role": "restore"}}})
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	if err := w.Apply(ctx, "a", true); !errors.Is(err, ErrDataJobs) || !strings.Contains(err.Error(), "kuso-shop/r") {
		t.Fatalf("err = %v", err)
	}
	if n, _ := cs.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{}); n.Spec.Unschedulable {
		t.Error("the node was cordoned")
	}
	if err := w.Apply(ctx, "a", false); err != nil {
		t.Errorf("without a reboot: %v", err)
	}
}

// Patched without a reboot, or with the drain blocked, the node reports no
// updates left; the reboot the apply asked for must still be possible.
func TestApplyRebootsAPatchedNode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		probe       string
		allowReboot bool
		want        string
	}{
		{`{"count":0,"rebootRequired":true,"pkgMgr":"apt"}`, true, ""},
		{`{"count":0,"rebootRequired":true,"pkgMgr":"apt"}`, false, "--allow-reboot"},
		{`{"count":0,"rebootRequired":false,"pkgMgr":"apt"}`, true, "no applicable updates"},
		{`{"count":0,"rebootRequired":true,"pkgMgr":"unsupported"}`, true, "no applicable updates"},
	} {
		cs := kubefake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: map[string]string{Annotation: c.probe}}})
		err := (&Watcher{Kube: &kube.Client{Clientset: cs}}).Apply(ctx, "a", c.allowReboot)
		if c.want == "" {
			if err != nil {
				t.Errorf("%s reboot=%v: %v", c.probe, c.allowReboot, err)
			}
		} else if !errors.Is(err, ErrNothingToDo) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s reboot=%v: err = %v, want %q", c.probe, c.allowReboot, err, c.want)
		}
	}
}

func TestSetApplyStateKeepsAColouredLog(t *testing.T) {
	t.Parallel()
	const log = "\x1b[31mE: dpkg was interrupted\x1b[0m\n\a"
	cs := kubefake.NewSimpleClientset(&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "worker"}})
	w := &Watcher{Kube: &kube.Client{Clientset: cs}}
	if err := w.setApplyState(context.Background(), "worker", "failed", log); err != nil {
		t.Fatal(err)
	}
	n, err := cs.CoreV1().Nodes().Get(context.Background(), "worker", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var st struct{ Phase, Log string }
	if err := json.Unmarshal([]byte(n.Annotations[ApplyStateAnnotation]), &st); err != nil || st.Phase != "failed" || st.Log != log {
		t.Errorf("state = %q (%v)", n.Annotations[ApplyStateAnnotation], err)
	}
}

// Someone cordoned the node by hand (failing disk) before its updates were
// applied: the end of the apply must not put it back into service.
func TestApplyKeepsAnOperatorsCordon(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, byHand := range []bool{true, false} {
		for _, end := range []string{"rebooting", "done", "failed"} {
			cs := kubefake.NewSimpleClientset(&corev1.Node{
				ObjectMeta: metav1.ObjectMeta{Name: "a", Annotations: map[string]string{Annotation: `{"count":3,"pkgMgr":"apt"}`}},
				Spec:       corev1.NodeSpec{Unschedulable: byHand},
				Status: corev1.NodeStatus{NodeInfo: corev1.NodeSystemInfo{BootID: "one"},
					Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
			})
			w := &Watcher{Kube: &kube.Client{Clientset: cs}}
			if err := w.Apply(ctx, "a", true); err != nil {
				t.Fatal(err)
			}
			n, err := cs.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !n.Spec.Unschedulable || n.Annotations[CordonAnnotation] != "true" {
				t.Fatalf("while applying: %+v %v", n.Spec, n.Annotations)
			}
			n.Status.NodeInfo.BootID = "two"
			if _, err := cs.CoreV1().Nodes().Update(ctx, n, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := w.setApplyState(ctx, "a", end, ""); err != nil {
				t.Fatal(err)
			}
			w.reconcileReboots(ctx, slogDiscard())
			n, err = cs.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if n.Spec.Unschedulable != byHand || n.Annotations[CordonAnnotation] != "" || n.Annotations[keepCordonAnnotation] != "" {
				t.Errorf("cordoned by hand %v, apply ended %s: unschedulable=%v annotations=%v", byHand, end, n.Spec.Unschedulable, n.Annotations)
			}
		}
	}
}
