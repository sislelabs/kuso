package projects

import (
	"context"
	"errors"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

func TestCreate_LostRaceIsAConflict(t *testing.T) {
	t.Parallel()
	s := fakeService(t)
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoprojects", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(kube.GVRProjects.GroupResource(), "p")
	})
	if _, err := s.Create(context.Background(), CreateProjectRequest{Name: "p"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("got %v, want a conflict", err)
	}
}
