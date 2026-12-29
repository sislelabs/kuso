package logs

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// The fake clientset answers every pod log request with "fake logs".
func TestBuildLogs_LiveLinesAreRedacted(t *testing.T) {
	t.Parallel()
	pod := corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "victim-api-abc123-x", Namespace: "kuso",
			Labels: map[string]string{"app.kubernetes.io/instance": "victim-api-abc123"}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "build"}}},
		Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
	}
	var asked []string
	s := &Service{
		Namespace: "kuso",
		Kube:      &kube.Client{Clientset: kubefake.NewSimpleClientset(&pod)},
		BuildLogs: fakeBuildLogs{owner: map[string]string{"victim-api-abc123": "victim"}},
		BuildRedactor: func(_ context.Context, ns, build string) func(string) string {
			asked = append(asked, ns+"/"+build)
			return func(l string) string { return strings.ReplaceAll(l, "fake", "[redacted]") }
		},
	}

	out, _, err := s.TailSince(context.Background(), "victim", "api", "build:victim-api-abc123", 100, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("tail returned no lines")
	}
	for _, l := range out {
		if strings.Contains(l.Line, "fake") {
			t.Errorf("tail line not redacted: %q", l.Line)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sink := &recordingSink{}
	if _, err := s.Stream(ctx, "victim", "api", "build:victim-api-abc123", 10, sink); err != nil {
		t.Fatal(err)
	}
	logs := 0
	for _, f := range sink.frames {
		if f.Type != "log" {
			continue
		}
		logs++
		if strings.Contains(f.Line, "fake") {
			t.Errorf("stream line not redacted: %q", f.Line)
		}
	}
	if logs == 0 {
		t.Fatal("stream sent no log lines")
	}
	if len(asked) != 2 || asked[0] != "kuso/victim-api-abc123" {
		t.Errorf("redactor asked for %v", asked)
	}
}
