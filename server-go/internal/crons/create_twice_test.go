package crons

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

func TestAdd_LostRaceIsAConflict(t *testing.T) {
	t.Parallel()
	s := overlapFixture(t)
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusocrons", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewAlreadyExists(kube.GVRCrons.GroupResource(), "a-b-n")
	})
	_, err := s.Add(context.Background(), "a", "b", CreateCronRequest{Name: "n", Schedule: "0 0 * * *", Command: []string{"x"}})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("service cron: got %v, want a conflict", err)
	}
	_, err = s.AddProject(context.Background(), "a", CreateProjectCronRequest{Name: "n", Kind: "http", URL: "https://example.com", Schedule: "0 0 * * *"})
	if !errors.Is(err, ErrConflict) {
		t.Errorf("project cron: got %v, want a conflict", err)
	}
}
