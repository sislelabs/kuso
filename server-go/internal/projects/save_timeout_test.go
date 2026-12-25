package projects

import (
	"context"
	"errors"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func TestPatchService_TimedOutWriteIsNotReportedAsSaved(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Port: 8080}),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("update", kube.GVRServices.Resource, func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, context.DeadlineExceeded
	})
	port := int32(3000)
	out, err := s.PatchService(context.Background(), "alpha", "web", PatchServiceRequest{Port: &port})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrPropagationPending) || out != nil {
		t.Fatalf("PatchService = %v, %v; want no service and the deadline error", out, err)
	}
}
