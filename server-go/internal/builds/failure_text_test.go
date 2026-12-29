package builds

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"kuso/server/internal/failures"
	"kuso/server/internal/kube"
)

type countingNotifier struct{ events []EventEnvelope }

func (r *countingNotifier) Emit(e EventEnvelope) { r.events = append(r.events, e) }

func runningBuild(name string) *kube.KusoBuild {
	return &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.Now(),
			Labels: map[string]string{kube.LabelProject: "alpha", kube.LabelService: "alpha-web"}},
		Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-web", Ref: "abc", Branch: "main", Image: &kube.KusoImage{Repository: "r/alpha/web", Tag: "abc"}},
	}
}

const serviceSecret = "tok_9f8e7d6c5b4a"

// failedJobAPI answers for a build whose Job failed: its pod's builder
// ended as term says, having printed log.
func failedJobAPI(t *testing.T, s *Service, build, log string, term corev1.ContainerStateTerminated) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/jobs/"+build):
			_ = json.NewEncoder(w).Encode(&batchv1.Job{TypeMeta: metav1.TypeMeta{Kind: "Job", APIVersion: "batch/v1"}, ObjectMeta: metav1.ObjectMeta{Name: build, Namespace: "kuso"},
				Status: batchv1.JobStatus{Failed: 1, Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: "True", Message: "Job has reached the specified backoff limit"}}}})
		case strings.HasSuffix(p, "/pods"):
			_ = json.NewEncoder(w).Encode(&corev1.PodList{TypeMeta: metav1.TypeMeta{Kind: "PodList", APIVersion: "v1"}, Items: []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "kuso"},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "buildkit"}}},
				Status:     corev1.PodStatus{ContainerStatuses: []corev1.ContainerStatus{{Name: "buildkit", State: corev1.ContainerState{Terminated: &term}}}}}}})
		case strings.HasSuffix(p, "/log"):
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(log))
		case strings.HasSuffix(p, "/secrets/"+kube.ServiceSecretName("alpha", "web")):
			_ = json.NewEncoder(w).Encode(&corev1.Secret{TypeMeta: metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"}, Data: map[string][]byte{"TOKEN": []byte(serviceSecret)}})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	t.Cleanup(srv.Close)
	s.Kube.Clientset = kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL})
}

func tickBuild(t *testing.T, s *Service, name string) (*kube.KusoBuild, *countingNotifier) {
	t.Helper()
	rec := &countingNotifier{}
	p := &Poller{Svc: s, Interval: time.Hour, Notifier: rec}
	for range 3 {
		if err := p.tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	b, err := s.Kube.GetKusoBuild(context.Background(), "kuso", name)
	if err != nil {
		t.Fatal(err)
	}
	return b, rec
}

// Vite, tsc and eslint colour their errors when CI is set.
func TestPoller_ColouredBuildErrorEndsTheBuild(t *testing.T) {
	t.Parallel()
	const log = "#12 2.31 vite v5.4.1 \x1b[32mbuilding for production...\x1b[39m\n" +
		"#12 2.90 \x1b[31merror during build:\x1b[39m\n" +
		"#12 2.90 \x1b[31msrc/main.js (3:7): Expected ';' but found \"x\"\x1b[39m\n" +
		"#12 ERROR: process \"/bin/sh -c npm run build\" did not complete successfully: exit code: 1\n"
	s := fakeService(t, seedService("alpha", "web"), seedBuild(runningBuild("alpha-web-abc")))
	failedJobAPI(t, s, "alpha-web-abc", log, corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"})
	b, rec := tickBuild(t, s, "alpha-web-abc")
	if buildPhase(b) != "failed" || !b.Spec.Done {
		t.Errorf("phase = %q done = %v, want a finished failed build", buildPhase(b), b.Spec.Done)
	}
	if active, err := s.findActiveForService(context.Background(), "kuso", "alpha", "alpha-web"); err != nil || active != "" {
		t.Errorf("the failed build %q still holds the service's queue (%v)", active, err)
	}
	if len(rec.events) != 1 {
		t.Errorf("%d notifications, want 1", len(rec.events))
	} else if card, _ := json.Marshal(rec.events[0]); strings.Contains(string(card), `\u001b`) {
		t.Errorf("the notification keeps the colour codes: %s", card)
	}
	if msg := b.Annotations[annMessage]; msg == "" || strings.ContainsAny(msg, "\x1b") || strings.Contains(msg, "[31m") {
		t.Errorf("message = %q, want the error without colour codes", msg)
	}
	var c failures.Classification
	if err := json.Unmarshal([]byte(b.Annotations[annClassification]), &c); err != nil || strings.Contains(c.Summary, "\x1b") {
		t.Errorf("classification = %q (%v)", b.Annotations[annClassification], err)
	}
}

// Stripping the colour code must not put a secret it splits back together.
func TestArchiveLogs_SecretSplitByAColourCode(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedService("alpha", "web"), seedBuild(runningBuild("alpha-web-abc")))
	log := "ERROR: failed to build: bad token " + serviceSecret[:6] + "\x1b[0m" + serviceSecret[6:] + "\n"
	failedJobAPI(t, s, "alpha-web-abc", log, corev1.ContainerStateTerminated{})
	b := runningBuild("alpha-web-abc")
	p := &Poller{Svc: s, LogArchive: &signalArchiver{logs: make(chan string, 1)}}
	p.archiveLogs(context.Background(), "kuso", b, "failed")
	got, err := s.Kube.GetKusoBuild(context.Background(), "kuso", b.Name)
	if err != nil {
		t.Fatal(err)
	}
	if msg := got.Annotations[annMessage]; !strings.Contains(msg, "failed to build") || strings.Contains(msg, serviceSecret) {
		t.Errorf("message = %q, want the error with the secret redacted", msg)
	}
}

func TestPoller_BuildCutOffByANodeRestart(t *testing.T) {
	t.Parallel()
	s := fakeService(t, seedService("alpha", "web"), seedBuild(runningBuild("alpha-web-abc")))
	failedJobAPI(t, s, "alpha-web-abc", "#9 [4/7] RUN npm ci\n#9 1.02 npm warn deprecated glob@7\n", corev1.ContainerStateTerminated{ExitCode: 255, Reason: "Unknown"})
	b, _ := tickBuild(t, s, "alpha-web-abc")
	if got := b.Annotations[annMessage]; got != failures.BuildInterruptedSummary {
		t.Errorf("message = %q, want %q", got, failures.BuildInterruptedSummary)
	}
	var c failures.Classification
	if err := json.Unmarshal([]byte(b.Annotations[annClassification]), &c); err != nil || c.Kind != failures.KindBuildInterrupted {
		t.Errorf("classification = %q (%v), want %s", b.Annotations[annClassification], err, failures.KindBuildInterrupted)
	}
}

// A build whose result could never be written outlives its Job.
func TestPoller_BuildThatOutlivedItsJobEnds(t *testing.T) {
	t.Parallel()
	b := runningBuild("alpha-web-abc")
	old := time.Now().Add(-buildStuckTimeout() - time.Hour)
	b.CreationTimestamp = metav1.NewTime(old)
	b.Annotations = map[string]string{annPhase: "running", annStartedAt: old.UTC().Format(time.RFC3339)}
	s := fakeService(t, seedService("alpha", "web"), seedBuild(b))
	got, rec := tickBuild(t, s, b.Name)
	if buildPhase(got) != "failed" || len(rec.events) != 1 {
		t.Fatalf("phase = %q, %d notifications, want failed and 1", buildPhase(got), len(rec.events))
	}
	if msg := got.Annotations[annMessage]; !strings.Contains(msg, "the build ran") {
		t.Errorf("message = %q says the build never ran", msg)
	}
}

func TestCancelForCI_CheckNameWithUnusualCharacters(t *testing.T) {
	t.Parallel()
	const name = "locale \U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F"
	b := runningBuild("b1")
	b.Annotations = map[string]string{annCIGate: ciGateWaiting, annPhase: "queued"}
	b.Labels[LabelBuildState] = "queued"
	s := fakeService(t, seedService("alpha", "web"), seedBuild(b))
	(&Poller{Svc: s}).cancelForCI(context.Background(), "kuso", b, ciGateFailed, "CI failed: "+name)
	got, err := s.Kube.GetKusoBuild(context.Background(), "kuso", "b1")
	if err != nil {
		t.Fatal(err)
	}
	if buildPhase(got) != "cancelled" || got.Annotations[annCIGate] != ciGateFailed {
		t.Errorf("phase = %q, gate = %q, want cancelled by the failed check", buildPhase(got), got.Annotations[annCIGate])
	}
}

func TestPoller_AnnouncesAGivenUpBuildOnce(t *testing.T) {
	t.Parallel()
	b := runningBuild("alpha-web-abc")
	b.Labels[LabelBuildState] = BuildStateDone
	b.Annotations = map[string]string{annPhase: "failed", annMessage: "could not create the build Job", AnnUnannounced: "true",
		annCompletedAt: time.Now().UTC().Format(time.RFC3339)}
	b.Spec.Done = true
	s := fakeService(t, seedService("alpha", "web"), seedBuild(b))
	got, rec := tickBuild(t, s, b.Name)
	if len(rec.events) != 1 {
		t.Errorf("%d notifications, want 1", len(rec.events))
	}
	if got.Annotations[AnnUnannounced] != "" {
		t.Error("the mark is still there")
	}
}
