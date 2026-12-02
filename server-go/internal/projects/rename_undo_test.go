package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/addonop"
)

// An apiserver blip right after the first copy must not leave a second
// production deployment of the service behind.
func TestRenameService_UndoRemovesTheCopyAfterABlip(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	blip, armed := 0, true
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch {
		case armed && a.GetVerb() == "create" && a.GetResource().Resource == "kusoenvironments":
			armed, blip = false, 2
		case blip > 0 && a.GetVerb() == "get" && a.GetResource().Resource == "kusoservices":
			blip--
			return true, nil, fmt.Errorf("connection refused")
		}
		return false, nil, nil
	})
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err == nil {
		t.Fatal("want an error")
	}
	blip = 0
	if _, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-production"); err == nil {
		t.Error("the copied production env is left behind")
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err == nil {
		t.Error("the copied service is left behind")
	}
	got := secretNames(t, cs)
	for _, n := range []string{"alpha-api-secrets", "alpha-api-production-secrets"} {
		if _, left := got[n]; left {
			t.Errorf("copied secret %s is left behind", n)
		}
	}
	if _, err := s.GetService(ctx, "alpha", "web"); err != nil {
		t.Errorf("old service: %v", err)
	}
}

// The undo itself can't reach the apiserver: the repair loop removes the
// copy once the claim has run out, and the old service is untouched.
func TestRenameRepair_UndoesARenameCutOffBeforeTheSwitch(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	blip, armed, dead := 0, true, true
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch {
		case armed && a.GetVerb() == "create" && a.GetResource().Resource == "kusoenvironments":
			armed, blip = false, 1
		case blip > 0 && a.GetVerb() == "get" && a.GetResource().Resource == "kusoservices":
			blip--
			return true, nil, fmt.Errorf("connection refused")
		case dead && a.GetVerb() == "delete":
			return true, nil, fmt.Errorf("connection refused")
		}
		return false, nil, nil
	})
	cs.PrependReactor("delete", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return dead && !strings.HasSuffix(a.(k8stesting.DeleteAction).GetName(), addonop.LockSuffix), nil, fmt.Errorf("connection refused")
	})
	_, err := s.RenameService(ctx, "alpha", "web", "api")
	if err == nil || !strings.Contains(err.Error(), "removed within a few minutes") {
		t.Fatalf("want an error that says the copy is left: %v", err)
	}
	dead = false
	s.repairRenames(ctx)
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err != nil {
		t.Fatalf("a claim that is still fresh must hold: %v", err)
	}
	expireRenameClaim(t, s, "alpha-api")
	s.repairRenames(ctx)
	if _, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-api-production"); err == nil {
		t.Error("the copied production env is left behind")
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err == nil {
		t.Error("the copied service is left behind")
	}
	got := secretNames(t, cs)
	for _, n := range []string{"alpha-api-secrets", "alpha-api-production-secrets"} {
		if _, left := got[n]; left {
			t.Errorf("copied secret %s is left behind", n)
		}
	}
	if got["alpha-web-secrets"]["TOKEN"] != "s3cret" {
		t.Errorf("old secret: %v", got["alpha-web-secrets"])
	}
	if _, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production"); err != nil {
		t.Errorf("old env: %v", err)
	}
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil || beingRenamed(svc) {
		t.Errorf("old service must be editable: %v %v", svc, err)
	}
}

// A copied Secret the undo couldn't delete must not lose the target that
// leads the repair loop to it: left alone, the next service of that name
// would mount it.
func TestRenameRepair_RemovesASecretTheUndoCouldNot(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	blip, armed, dead := 0, true, true
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		switch {
		case armed && a.GetVerb() == "create" && a.GetResource().Resource == "kusoenvironments":
			armed, blip = false, 1
		case blip > 0 && a.GetVerb() == "get" && a.GetResource().Resource == "kusoservices":
			blip--
			return true, nil, fmt.Errorf("connection refused")
		}
		return false, nil, nil
	})
	cs.PrependReactor("delete", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return dead && !strings.HasSuffix(a.(k8stesting.DeleteAction).GetName(), addonop.LockSuffix), nil, fmt.Errorf("connection refused")
	})
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err == nil {
		t.Fatal("want an error")
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err != nil {
		t.Fatalf("the target went while a copied secret stayed: %v", err)
	}
	dead = false
	expireRenameClaim(t, s, "alpha-api")
	s.repairRenames(ctx)
	got := secretNames(t, cs)
	for _, n := range []string{"alpha-api-secrets", "alpha-api-production-secrets"} {
		if _, left := got[n]; left {
			t.Errorf("copied secret %s is left behind", n)
		}
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err == nil {
		t.Error("the copied service is left behind")
	}
}

// Cut off after the switch: the repair loop finishes the rename.
func TestRenameRepair_FinishesARenameCutOffAfterTheSwitch(t *testing.T) {
	s, cs := strictRename(t)
	ctx := context.Background()
	fail := true
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("delete", "kusoenvironments", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return fail, nil, fmt.Errorf("apiserver gone")
	})
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err == nil {
		t.Fatal("want an error")
	}
	fail = false
	expireRenameClaim(t, s, "alpha-api")
	s.repairRenames(ctx)
	if _, err := s.GetService(ctx, "alpha", "web"); !errors.Is(err, ErrNotFound) {
		t.Errorf("old service: %v", err)
	}
	svc, err := s.GetService(ctx, "alpha", "api")
	if err != nil {
		t.Fatal(err)
	}
	if svc.Annotations[annRenamedFrom] != "" || svc.Annotations[annRenameClaim] != "" {
		t.Errorf("markers left: %v", svc.Annotations)
	}
	if got := secretNames(t, cs); got["alpha-api-secrets"]["TOKEN"] != "s3cret" {
		t.Errorf("variables: %v", got)
	}
}
