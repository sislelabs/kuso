package handlers

import (
	"context"
	"testing"

	"kuso/server/internal/kube"
)

type fakeFirstBuild struct{ calls int }

func (f *fakeFirstBuild) CreateForService(context.Context, string, string, string) error {
	f.calls++
	return nil
}

func TestTriggerFirstBuild_SkipIgnoredForImageRuntime(t *testing.T) {
	t.Parallel()
	svc := &kube.KusoService{}
	svc.Spec.Runtime = "image"
	h := &ProjectsHandler{FirstBuildTrigger: &fakeFirstBuild{}}
	if got := h.triggerFirstBuild(context.Background(), "demo", svc, true); got != nil {
		t.Fatalf("image runtime has nothing to build; want nil, got %+v", got)
	}
}
