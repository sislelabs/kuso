package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/go-chi/chi/v5"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"kuso/server/internal/db/dbtest"
	"kuso/server/internal/kube"
)

// "No pods" and "nobody could count the pods" have to look different.
func TestEnvMetrics_SaysWhenMetricsServerIsMissing(t *testing.T) {
	d := dbtest.Open(t)
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
		map[schema.GroupVersionResource]string{kube.GVREnvironments: "KusoEnvironmentList"})
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso"},
		Spec:       kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web"},
	})
	if err != nil {
		t.Fatal(err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(kube.GVREnvironments.GroupVersion().WithKind("KusoEnvironment"))
	if err := dyn.Tracker().Create(kube.GVREnvironments, u, "kuso"); err != nil {
		t.Fatal(err)
	}
	r := chi.NewRouter()
	(&KubernetesHandler{Kube: &kube.Client{Dynamic: dyn}, Namespace: "kuso", DB: d, Logger: quietLogger()}).Mount(r)

	prev := listPodMetrics
	t.Cleanup(func() { listPodMetrics = prev; ResetPodMetricsCacheForTesting() })
	for _, missing := range []bool{true, false} {
		ResetPodMetricsCacheForTesting()
		listPodMetrics = func(context.Context, *kube.Client, string) (*unstructured.UnstructuredList, error) {
			if missing {
				return nil, errors.New("the server could not find the requested resource")
			}
			return &unstructured.UnstructuredList{}, nil
		}
		rr := auditDo(t, r, auditAdmin, "GET", "/api/kubernetes/envs/alpha-web-production/metrics", "")
		var got struct {
			Pods             []any `json:"pods"`
			MetricsAvailable *bool `json:"metricsAvailable"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != 200 {
			t.Fatalf("%d %s: %v", rr.Code, rr.Body, err)
		}
		if got.Pods == nil || got.MetricsAvailable == nil || *got.MetricsAvailable == missing {
			t.Errorf("metrics-server missing = %v: %s", missing, rr.Body)
		}
	}
}
