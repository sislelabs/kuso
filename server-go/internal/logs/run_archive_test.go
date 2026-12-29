package logs

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

type frames []Frame

func (f *frames) Write(x Frame) error { *f = append(*f, x); return nil }

// H3: a finished run's output is served from the archive.
func TestRunOutputSurvivesThePod(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{kube.GVRRuns: "KusoRunList"})
	m, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoRun{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-run-1", Namespace: "kuso"},
		Spec:       kube.KusoRunSpec{Project: "alpha", Service: "alpha-web"},
	})
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
	if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	s := &Service{
		Kube:      &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()},
		Namespace: "kuso",
		BuildLogs: fakeBuildLogs{
			owner: map[string]string{"run:alpha-web-run-1": "alpha"},
			logs:  map[string]string{"run:alpha-web-run-1": "2026-11-30T10:00:00.5Z one\n2026-11-30T10:00:01Z two\n"},
		},
	}
	ctx := context.Background()
	got, _, err := s.TailSince(ctx, "alpha", "web", "run:alpha-web-run-1", 100, time.Unix(0, 0))
	if err != nil || len(got) != 2 || got[0].Line != "one" || got[0].TS == "" {
		t.Fatalf("TailSince = %+v, %v", got, err)
	}
	got, _, _ = s.TailSince(ctx, "alpha", "web", "run:alpha-web-run-1", 1, time.Time{})
	if len(got) != 1 || got[0].Line != "two" {
		t.Fatalf("tail 1 = %+v", got)
	}
	if _, _, err := s.TailSince(ctx, "beta", "web", "run:alpha-web-run-1", 100, time.Time{}); err == nil {
		t.Error("another project read the run's output")
	}
	var f frames
	if _, err := s.Stream(ctx, "alpha", "web", "run:alpha-web-run-1", 100, &f); err != nil {
		t.Fatal(err)
	}
	if len(f) != 3 || f[0].Line != "one" || f[0].Ts == "" || f[2].Value != "completed" {
		t.Errorf("stream frames = %+v", f)
	}
}
