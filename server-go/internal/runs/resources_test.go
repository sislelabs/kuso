package runs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/kube"
)

func TestCreate_PlumbsResources(t *testing.T) {
	t.Parallel()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRRuns:         "KusoRunList",
		kube.GVRServices:     "KusoServiceList",
		kube.GVREnvironments: "KusoEnvironmentList",
		kube.GVRProjects:     "KusoProjectList",
	})
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-web",
			Image: &kube.KusoImage{Repository: "registry.local/alpha/web", Tag: "sha1"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVREnvironments.GroupVersion().WithKind("KusoEnvironment"))
	if err := dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	s := New(&kube.Client{Dynamic: dyn}, "kuso", slog.Default())

	var req CreateRunRequest
	if err := json.Unmarshal([]byte(`{"command":["migrate"],"resources":{"limits":{"memory":"2Gi"}}}`), &req); err != nil {
		t.Fatal(err)
	}
	run, err := s.Create(context.Background(), "alpha", "web", req)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	limits, _ := run.Spec.Resources["limits"].(map[string]any)
	if limits["memory"] != "2Gi" {
		t.Errorf("run resources = %v, want limits.memory=2Gi", run.Spec.Resources)
	}

	time.Sleep(2 * time.Millisecond) // run names are millisecond-stamped
	run, err = s.Create(context.Background(), "alpha", "web", CreateRunRequest{Command: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if run.Spec.Resources != nil {
		t.Errorf("no resources requested, got %v (want chart default)", run.Spec.Resources)
	}

	// A limit below the chart's default request must bring the request
	// down with it, or the Job is invalid.
	time.Sleep(2 * time.Millisecond)
	req = CreateRunRequest{}
	if err := json.Unmarshal([]byte(`{"command":["x"],"resources":{"limits":{"memory":"48Mi","cpu":"50m"}}}`), &req); err != nil {
		t.Fatal(err)
	}
	if run, err = s.Create(context.Background(), "alpha", "web", req); err != nil {
		t.Fatal(err)
	}
	if requests, _ := run.Spec.Resources["requests"].(map[string]any); requests["memory"] != "48Mi" || requests["cpu"] != "50m" {
		t.Errorf("run resources = %v, want requests equal to the limits", run.Spec.Resources)
	}
	time.Sleep(2 * time.Millisecond)
	req = CreateRunRequest{}
	if err := json.Unmarshal([]byte(`{"command":["x"],"resources":{"limits":{"memory":"48Mi"},"requests":{"memory":"1Gi"}}}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), "alpha", "web", req); !errors.Is(err, ErrInvalid) {
		t.Errorf("request above its limit: %v, want ErrInvalid", err)
	}

	req = CreateRunRequest{}
	if err := json.Unmarshal([]byte(`{"command":["x"],"resources":{"limits":{"memory":"512m"}}}`), &req); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(context.Background(), "alpha", "web", req); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "512Mi") {
		t.Errorf("memory limit 512m: %v, want ErrInvalid suggesting 512Mi", err)
	}

	if err := json.Unmarshal([]byte(`{"command":["x"],"resources":{"limits":{"memory":"lots"}}}`), &req); err == nil {
		t.Error("invalid quantity decoded without error")
	}
}
