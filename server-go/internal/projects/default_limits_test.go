package projects

import (
	"context"
	"errors"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// The project's LimitRange gives a container without a limit 1Gi, so a pod
// asking for more was refused by Kubernetes on every deploy.
func TestResourceRequestAboveTheProjectsDefaultLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	big := map[string]any{"requests": map[string]any{"memory": "2Gi"}}
	quota := &kube.KusoProjectQuota{Enabled: new(true)}
	for _, c := range []struct {
		name   string
		spec   kube.KusoProjectSpec
		res    map[string]any
		refuse bool
	}{
		{"own namespace", kube.KusoProjectSpec{Namespace: "alpha-ns", Quota: quota}, big, true},
		{"with a limit", kube.KusoProjectSpec{Namespace: "alpha-ns", Quota: quota}, map[string]any{"requests": map[string]any{"memory": "2Gi"}, "limits": map[string]any{"memory": "3Gi"}}, false},
		{"higher default", kube.KusoProjectSpec{Namespace: "alpha-ns", Quota: &kube.KusoProjectQuota{Enabled: new(true), DefaultPodMemoryLimit: "4Gi"}}, big, false},
		{"shared namespace", kube.KusoProjectSpec{Quota: quota}, big, false},
	} {
		s := fakeService(t, seedProject("alpha", c.spec))
		proj, err := s.Get(ctx, "alpha")
		if err != nil {
			t.Fatal(err)
		}
		err = s.checkDefaultLimits(proj, nil, c.res)
		if c.refuse != errors.Is(err, ErrInvalid) || (c.refuse && (!strings.Contains(err.Error(), "2Gi") || !strings.Contains(err.Error(), "1Gi"))) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	s := fakeService(t, seedProject("alpha", kube.KusoProjectSpec{Namespace: "alpha-ns", Quota: quota}))
	if _, err := s.AddService(ctx, "alpha", CreateServiceRequest{Name: "web", Runtime: "dockerfile", Resources: &big}); !errors.Is(err, ErrInvalid) {
		t.Errorf("create: %v", err)
	}
}
