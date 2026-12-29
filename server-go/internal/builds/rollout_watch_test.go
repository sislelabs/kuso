package builds

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/scaledown"
)

type rolloutFixture struct {
	t    *testing.T
	p    *Poller
	em   *recordingEmitter
	pods []*corev1.Pod
	done time.Time
}

// newRolloutFixture is a build just promoted onto production by the poller.
func newRolloutFixture(t *testing.T) *rolloutFixture {
	t.Helper()
	env := promoEnv("production", "main", "t1", "b1")
	b := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "b1", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "web"}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Branch: "main", Ref: "main-x",
			Image: &kube.KusoImage{Repository: RegistryHost + "/alpha/web", Tag: "t1"}},
	}
	s := fakeService(t, seedProject("alpha", "main", "https://github.com/example/alpha", 0), seedService("alpha", "web"), seedBuild(b),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", env))
	f := &rolloutFixture{t: t, em: &recordingEmitter{}}
	f.p = &Poller{Svc: s, Notifier: f.em}
	f.p.podsByInstance = func(_, _ string) ([]*corev1.Pod, bool) { return f.pods, true }
	if err := f.p.markSucceeded(context.Background(), "kuso", b); err != nil {
		t.Fatal(err)
	}
	f.done = time.Now()
	return f
}

func (f *rolloutFixture) build() *kube.KusoBuild {
	f.t.Helper()
	b, err := f.p.Svc.Kube.GetKusoBuild(context.Background(), "kuso", "b1")
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *rolloutFixture) at(after time.Duration) []string {
	f.t.Helper()
	if b := f.build(); b.Labels[labelRolloutWatch] != "" {
		if err := f.p.watchRollout(context.Background(), "kuso", b, f.done.Add(after)); err != nil {
			f.t.Fatal(err)
		}
	}
	var out []string
	for _, e := range f.em.events {
		out = append(out, e.Type+" "+e.Title)
	}
	return out
}

func (f *rolloutFixture) pod(tag string, readyAfter time.Duration, waiting string) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "p-" + tag, Labels: map[string]string{"pod-template-hash": tag}, CreationTimestamp: metav1.NewTime(f.done)},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: RegistryHost + "/alpha/web:" + tag}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	if readyAfter >= 0 {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(f.done.Add(readyAfter))}}
	}
	if waiting != "" {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", RestartCount: 3, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: waiting}}}}
	}
	return p
}

func TestRolloutWatch_DeployedOnceItServes(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	if len(f.em.events) != 0 {
		t.Fatalf("said at promotion: %+v", f.em.events)
	}
	f.pods = []*corev1.Pod{f.pod("t0", 0, ""), f.pod("t1", 20*time.Second, "")}
	if got := f.at(30 * time.Second); len(got) != 0 {
		t.Fatalf("ready for 10 s: %v", got)
	}
	got := f.at(60 * time.Second)
	if len(got) != 1 || !strings.HasPrefix(got[0], "build.succeeded ✓ Deployed · ") {
		t.Fatalf("events = %v", got)
	}
	if got := f.at(90 * time.Second); len(got) != 1 {
		t.Errorf("said twice: %v", got)
	}
}

// The reviewer's repro: the app starts, then crashes; then a fixed config
// lets the same version serve.
func TestRolloutWatch_NotServingThenCorrected(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	f.pods = []*corev1.Pod{f.pod("t1", -1, "CrashLoopBackOff")}
	got := f.at(time.Minute)
	if len(got) != 1 || !strings.HasPrefix(got[0], "build.failed ✗ Not serving · alpha/web → production") || f.em.events[0].Severity != "error" {
		t.Fatalf("events = %v", got)
	}
	if got = f.at(2 * time.Minute); len(got) != 1 {
		t.Fatalf("repeated: %v", got)
	}
	f.pods = []*corev1.Pod{f.pod("t1", 3*time.Minute, "")}
	if got = f.at(5 * time.Minute); len(got) != 2 || !strings.HasPrefix(got[1], "build.succeeded ✓ Deployed · ") {
		t.Fatalf("events = %v", got)
	}
}

// Several services deployed at once: a replica waits seconds for the room the
// others free. Only one that keeps waiting is a failure.
func TestRolloutWatch_ShortWaitForANodeIsNoFailure(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	pending := f.pod("t1", -1, "")
	pending.Name, pending.Status.Phase = "p-2", corev1.PodPending
	pending.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable",
		Message:            "0/3 nodes are available: 1 Insufficient cpu, 2 node(s) didn't match pod topology spread constraints.",
		LastTransitionTime: metav1.NewTime(f.done.Add(15 * time.Second))}}
	f.pods = []*corev1.Pod{pending}
	if got := f.at(20 * time.Second); len(got) != 0 {
		t.Fatalf("waiting for 5 s: %v", got)
	}
	got := f.at(3 * time.Minute)
	if len(got) != 1 || !strings.HasPrefix(got[0], "build.failed ") || !strings.Contains(f.em.events[0].Description, "different nodes") {
		t.Fatalf("events = %+v", f.em.events)
	}
}

// A failure in several envs names them all, so one of them deploying later
// doesn't close it (db.deployedLater).
func TestRolloutWatch_NotServingNamesEveryEnv(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	if _, err := f.p.Svc.Kube.CreateKusoEnvironment(context.Background(), "kuso", promoEnv("staging", "main", "t1", "b1")); err != nil {
		t.Fatal(err)
	}
	f.pods = []*corev1.Pod{f.pod("t1", -1, "CrashLoopBackOff")}
	if f.at(time.Minute); len(f.em.events) != 1 || f.em.events[0].Extra["envs"] != "production,staging" {
		t.Fatalf("events = %+v", f.em.events)
	}
}

// Operator down: the old pods keep serving the old version.
func TestRolloutWatch_NeverRolledOut(t *testing.T) {
	t.Parallel()
	f := newRolloutFixture(t)
	f.pods = []*corev1.Pod{f.pod("t0", 0, "")}
	if got := f.at(9 * time.Minute); len(got) != 0 {
		t.Fatalf("events = %v", got)
	}
	if got := f.at(11 * time.Minute); len(got) != 1 || !strings.Contains(f.em.events[0].Description, "kuso-operator") {
		t.Fatalf("events = %v", got)
	}
	if f.at(2 * time.Hour); f.build().Labels[labelRolloutWatch] != "" {
		t.Error("watched forever")
	}
}

// Asleep or stopped: nothing runs the version, so the card says so instead
// of "Deployed". Replaced by a later build: that one's card is the news.
func TestRolloutWatch_AsleepAndSuperseded(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(*kube.KusoEnvironment){
		"asleep":     func(e *kube.KusoEnvironment) { e.Spec.SetReplicaCount(0) },
		"is asleep":  func(e *kube.KusoEnvironment) { e.Annotations[scaledown.PreSleepReplicasAnnotation] = "1" },
		"stopped":    func(e *kube.KusoEnvironment) { e.Spec.Stopped = true },
		"superseded": func(e *kube.KusoEnvironment) { e.Annotations[annPromotedBuild] = "b2" },
	} {
		f := newRolloutFixture(t)
		if _, err := f.p.Svc.Kube.UpdateKusoEnvironmentWithRetry(context.Background(), "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error { mut(e); return nil }); err != nil {
			t.Fatal(err)
		}
		got := f.at(20 * time.Second)
		switch {
		case name == "superseded":
			if len(got) != 0 {
				t.Errorf("%s: %v", name, got)
			}
		case len(got) != 1 || !strings.HasPrefix(got[0], "build.succeeded ○ Deployed, not running · ") || !strings.Contains(f.em.events[0].Description, name):
			t.Errorf("%s: %v", name, got)
		}
		if f.build().Labels[labelRolloutWatch] != "" {
			t.Errorf("%s: still watched", name)
		}
	}
}

// The chaos repro: a crashlooping version is reported, then the user stops
// it (or sleep parks it). That is no recovery; only a Ready pod of the new
// image is.
func TestRolloutWatch_StoppingAFailureIsNoCorrection(t *testing.T) {
	t.Parallel()
	for name, mut := range map[string]func(*kube.KusoEnvironment){
		"stopped": func(e *kube.KusoEnvironment) { e.Spec.Stopped = true },
		"asleep":  func(e *kube.KusoEnvironment) { e.Spec.SetReplicaCount(0) },
	} {
		f := newRolloutFixture(t)
		f.pods = []*corev1.Pod{f.pod("t1", -1, "CrashLoopBackOff")}
		if got := f.at(time.Minute); len(got) != 1 || !strings.HasPrefix(got[0], "build.failed ✗ Not serving") {
			t.Fatalf("%s: events = %v", name, got)
		}
		if _, err := f.p.Svc.Kube.UpdateKusoEnvironmentWithRetry(context.Background(), "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error { mut(e); return nil }); err != nil {
			t.Fatal(err)
		}
		f.pods = nil
		if got := f.at(2 * time.Minute); len(got) != 1 {
			t.Fatalf("%s: stopping a failure said %v", name, got)
		}
		if f.build().Labels[labelRolloutWatch] != rolloutReported {
			t.Errorf("%s: stopped watching for a real recovery", name)
		}
		if f.at(2 * time.Hour); len(f.em.events) != 1 || f.build().Labels[labelRolloutWatch] != "" {
			t.Errorf("%s: after the correction window: %d events, label %q", name, len(f.em.events), f.build().Labels[labelRolloutWatch])
		}
	}
}
