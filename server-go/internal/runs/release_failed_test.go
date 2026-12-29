package runs

import (
	"context"
	"log/slog"
	"strings"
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

// A run whose helm release failed (the apiserver refused its Job) has no
// Job, so it waited out its timeout plus jobLostGrace while `run -f` and
// MCP wait sat silent. It fails on the next tick with the release's reason.
func TestTickFailsRunWhoseReleaseFailed(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns: "KusoRunList", kube.GVRProjects: "KusoProjectList",
	})
	const reason = `failed to install release: Job.batch "r" is invalid: spec.template.spec.containers[0].resources.requests: Invalid value: "128Mi": must be less than or equal to memory limit of 48Mi`
	for name, status := range map[string]map[string]any{
		"broken": {"conditions": []any{
			map[string]any{"type": "Initialized", "status": "True"},
			map[string]any{"type": "ReleaseFailed", "status": "True", "reason": "InstallError", "message": reason},
		}},
		"rendering": {"conditions": []any{map[string]any{"type": "ReleaseFailed", "status": "False"}}},
	} {
		r := &kube.KusoRun{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", CreationTimestamp: metav1.NewTime(time.Now()),
				Labels: map[string]string{labelRunPhase: "pending"}, Annotations: map[string]string{annRunPhase: "pending"}},
			Spec:   kube.KusoRunSpec{Project: "alpha", TimeoutSeconds: 600},
			Status: status,
		}
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(r)
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRRuns.GroupVersion().WithKind("KusoRun"))
		if err := dyn.Tracker().Create(kube.GVRRuns, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	p := &Poller{Svc: &Service{Kube: &kube.Client{Dynamic: dyn, Clientset: kubefake.NewSimpleClientset()}, Namespace: "kuso"}, Logger: slog.Default()}
	if err := p.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	get := func(name string) *kube.KusoRun {
		r, err := p.Svc.Kube.GetKusoRun(context.Background(), "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := get("broken"); r.Annotations[annRunPhase] != "failed" || !strings.Contains(r.Annotations[annRunMessage], "must be less than or equal to memory limit") {
		t.Errorf("run with a failed release: phase %q message %q, want failed with the release's reason", r.Annotations[annRunPhase], r.Annotations[annRunMessage])
	}
	if r := get("rendering"); r.Annotations[annRunPhase] != "pending" {
		t.Errorf("run whose Job is not rendered yet: phase %q, want pending", r.Annotations[annRunPhase])
	}
}
