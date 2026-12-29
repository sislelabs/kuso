package projects

import (
	"context"
	"errors"
	"testing"

	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"
)

// P5: a dry run of staged changes says what each one does, validates like
// the real write, and writes nothing.
func TestPreviewServiceChanges(t *testing.T) {
	t.Parallel()
	s := stagedFixture(t)
	ctx := context.Background()
	port := int32(9090)
	args := map[string]string{"NPM_TOKEN": "secret"}
	prev, err := s.PreviewServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{
		EnvSet:   []ServiceChangeEnvSet{{Name: "SEED", Value: "y"}, {Name: "NEW", Value: "z"}},
		EnvUnset: []string{"MISSING"},
		Patch:    &PatchServiceRequest{Port: &port, BuildArgs: &args},
	})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range prev.Env {
		got[e.Name] = e.Action
	}
	if got["SEED"] != "change" || got["NEW"] != "add" || got["MISSING"] != "absent" || !prev.RollsOut {
		t.Errorf("env = %+v, rollsOut %v", prev.Env, prev.RollsOut)
	}
	if prev.Patch == nil || *prev.Patch.Before.Port != 8080 || *prev.Patch.After.Port != 9090 {
		t.Fatalf("patch = %+v", prev.Patch)
	}
	if (*prev.Patch.After.BuildArgs)["NPM_TOKEN"] != EnvMaskSentinel {
		t.Errorf("a build arg value was echoed: %v", *prev.Patch.After.BuildArgs)
	}
	for _, a := range s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).Actions() {
		switch a.(type) {
		case k8stesting.CreateAction, k8stesting.UpdateAction, k8stesting.PatchAction, k8stesting.DeleteAction:
			t.Errorf("a dry run wrote: %s %s", a.GetVerb(), a.GetResource().Resource)
		}
	}
	bad := int32(0)
	if _, err := s.PreviewServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{Patch: &PatchServiceRequest{Port: &bad}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("port 0: %v", err)
	}
	if _, err := s.PreviewServiceChanges(ctx, "alpha", "web", ServiceChangesRequest{EnvSet: []ServiceChangeEnvSet{{Name: "1BAD", Value: "x"}}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad name: %v", err)
	}
}
