package projects

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

var requestAboveLimit = map[string]any{"requests": map[string]any{"cpu": "2"}, "limits": map[string]any{"cpu": "1"}}

func TestRequestAboveLimitIsRefused(t *testing.T) {
	ctx := context.Background()
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{Project: "p", Runtime: "dockerfile"}),
		seedEnv("p", "web", "production", "main", "p-web-production"),
		seedEnv("p", "web", "staging", "staging", "p-web-staging"))
	refused := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "above the cpu limit") {
			t.Errorf("%s: got %v", what, err)
		}
	}
	_, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Resources: &requestAboveLimit})
	refused("service", err)
	_, err = s.AddService(ctx, "p", CreateServiceRequest{Name: "api", Runtime: "dockerfile", Resources: &requestAboveLimit})
	refused("new service", err)
	raw, _ := json.Marshal(requestAboveLimit)
	_, err = s.PatchEnvOverrides(ctx, "p", "web", "staging", PatchEnvOverridesRequest{Set: map[string]json.RawMessage{"resources": raw}})
	refused("environment override", err)

	s.PodSizeResources = func(context.Context, string) (map[string]any, bool, error) { return requestAboveLimit, true, nil }
	_, err = s.AddService(ctx, "p", CreateServiceRequest{Name: "sized", Runtime: "dockerfile", Size: "odd"})
	refused("pod size", err)

	if err := validateProjectQuota(&kube.KusoProjectQuota{DefaultPodCPURequest: "2"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("project default above the chart's default limit: got %v", err)
	}
	small := map[string]any{"limits": map[string]any{"cpu": "50m"}}
	if _, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Resources: &small, Scale: &PatchScaleRequest{Min: new(1), Max: new(3)}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("limit under the autoscaler's request: got %v", err)
	}
}

func TestServiceStoredWithRequestAboveLimitStaysEditable(t *testing.T) {
	ctx := context.Background()
	s := fakeService(t, seedProject("p", kube.KusoProjectSpec{}),
		seedService("p", "web", kube.KusoServiceSpec{Project: "p", Runtime: "dockerfile", Port: 80, Resources: requestAboveLimit}),
		seedEnv("p", "web", "production", "main", "p-web-production"))
	// The settings form sends the resources along with what was changed.
	got, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Port: new(int32(81)), Scale: &PatchScaleRequest{Max: new(2)}, Resources: &requestAboveLimit})
	if err != nil || got.Spec.Port != 81 {
		t.Fatalf("edit of another field: %v", err)
	}
	worse := map[string]any{"requests": map[string]any{"cpu": "3"}, "limits": map[string]any{"cpu": "1"}}
	if _, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Resources: &worse}); !errors.Is(err, ErrInvalid) {
		t.Errorf("another bad value: got %v", err)
	}
	good := map[string]any{"requests": map[string]any{"cpu": "1"}, "limits": map[string]any{"cpu": "1"}}
	if _, err := s.PatchService(ctx, "p", "web", PatchServiceRequest{Resources: &good}); err != nil {
		t.Errorf("the repair: %v", err)
	}
}
