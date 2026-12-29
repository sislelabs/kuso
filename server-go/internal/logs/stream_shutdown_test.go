package logs

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// stopOnLog cancels the stream at its first log line, as a server shutdown
// does while the pod is still running.
type stopOnLog struct {
	recordingSink
	cancel context.CancelFunc
}

func (s *stopOnLog) Write(f Frame) error {
	if s.cancel != nil && f.Type == "log" {
		s.cancel()
	}
	return s.recordingSink.Write(f)
}

func TestStream_ShutdownIsNotTheEndOfAJob(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		env, label string
		gvr        schema.GroupVersionResource
		kind       string
		cr         any
	}{
		{"build:shop-api-1", "app.kubernetes.io/instance", kube.GVRBuilds, "KusoBuild", &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-api-1", Namespace: "kuso"},
			Spec:       kube.KusoBuildSpec{Project: "shop"},
		}},
		{"run:shop-api-1", "kuso.sislelabs.com/run", kube.GVRRuns, "KusoRun", &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: "shop-api-1", Namespace: "kuso"},
			Spec:       kube.KusoRunSpec{Project: "shop"},
		}},
	} {
		for _, stopped := range []bool{true, false} {
			pod := testPod("shop-api-1-x")
			pod.Labels = map[string]string{tc.label: "shop-api-1"}
			dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{tc.gvr: tc.kind + "List"})
			seedCR(t, dyn, tc.gvr, tc.kind, tc.cr)
			s := &Service{Namespace: "kuso", Kube: &kube.Client{Clientset: fake.NewSimpleClientset(&pod), Dynamic: dyn}}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			sink := &stopOnLog{}
			if stopped {
				sink.cancel = cancel
			}
			if _, err := s.Stream(ctx, "shop", "api", tc.env, 10, sink); err != nil {
				t.Fatalf("%s: %v", tc.env, err)
			}
			cancel()
			completed := false
			for _, f := range sink.frames {
				completed = completed || (f.Type == "phase" && f.Pod == "" && f.Value == "completed")
			}
			if completed == stopped {
				t.Errorf("%s stopped=%v: completed frame sent = %v", tc.env, stopped, completed)
			}
		}
	}
}
