package projects

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

func deleteRaceService(t *testing.T, seeds ...seed) (*Service, *dynamicfake.FakeDynamicClient) {
	t.Helper()
	s := fakeService(t, seeds...)
	s.Kube.ProjectNamespace = "kuso"
	return s, s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient)
}

func lateService(project, short string) *kube.KusoService {
	return &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name:   project + "-" + short,
			Labels: map[string]string{labelProject: project, labelService: short},
		},
		Spec: kube.KusoServiceSpec{Project: project},
	}
}

// C-1 probe b: a create on another replica that lands while the delete runs
// must not outlive the project.
func TestProjectDelete_CreateDuringDeleteDoesNotOutliveIt(t *testing.T) {
	t.Parallel()
	s, dyn := deleteRaceService(t,
		seedProject("shop", kube.KusoProjectSpec{}),
		seedService("shop", "api", kube.KusoServiceSpec{Project: "shop"}),
	)
	var once atomic.Bool
	var lateErr error
	s.Kube.Dynamic = kubetest.Hook(dyn, func(verb, resource, _ string) error {
		if verb == "delete" && resource == "kusoservices" && once.CompareAndSwap(false, true) {
			_, lateErr = s.Kube.CreateKusoService(context.Background(), "kuso", lateService("shop", "late"))
		}
		return nil
	})
	if err := s.DeleteWithOptions(context.Background(), "shop", DeleteProjectOptions{}); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !errors.Is(lateErr, kube.ErrProjectDeleting) {
		t.Fatalf("late create: err = %v, want ErrProjectDeleting", lateErr)
	}
	if _, err := s.Kube.GetKusoService(context.Background(), "kuso", "shop-late"); err == nil {
		t.Fatal("service created during the delete outlived the project")
	}
}

// A create that read the project before the mark and landed after it is
// undone by its own second look.
func TestGuardProjectCreate_UndoesCreateThatRacedTheMark(t *testing.T) {
	t.Parallel()
	s, dyn := deleteRaceService(t, seedProject("shop", kube.KusoProjectSpec{}))
	s.Kube.Dynamic = kubetest.Hook(dyn, func(verb, resource, _ string) error {
		if verb != "create" || resource != "kusoservices" {
			return nil
		}
		_, err := s.Kube.UpdateKusoProjectWithRetry(context.Background(), "kuso", "shop", func(p *kube.KusoProject) error {
			p.Annotations = map[string]string{kube.AnnotationProjectDeleting: "now"}
			return nil
		})
		return err
	})
	_, err := s.Kube.CreateKusoService(context.Background(), "kuso", lateService("shop", "api"))
	if !errors.Is(err, kube.ErrProjectDeleting) {
		t.Fatalf("err = %v, want ErrProjectDeleting", err)
	}
	if _, err := s.Kube.GetKusoService(context.Background(), "kuso", "shop-api"); err == nil {
		t.Fatal("the create was not undone")
	}
}

// C-1 probe a: an env group create under way when the delete starts. No new
// operation may start, the leader must not take one up, and the delete waits
// for the running one to let go of its group.
func TestProjectDelete_EnvGroupOperations(t *testing.T) {
	op := newEnvGroupOp(EnvGroupOpCreate, 3)
	op.Request = &CreateEnvGroupRequest{Name: "qa"}
	raw, _ := json.Marshal(op)
	proj := seedProject("shop", kube.KusoProjectSpec{})
	proj.obj.SetAnnotations(map[string]string{kube.AnnotationEnvGroupOpPrefix + "qa": string(raw)})
	s, _ := deleteRaceService(t, proj)
	s.Kube.Clientset = kubefake.NewSimpleClientset()

	held, err := addonop.For(s.Kube).Lock(context.Background(), "kuso", envGroupLock("shop", "qa"), "environment create", addonop.KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	prevWait := envLockWait
	envLockWait = 300 * time.Millisecond
	t.Cleanup(func() { envLockWait = prevWait })

	err = s.DeleteWithOptions(context.Background(), "shop", DeleteProjectOptions{})
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("delete while the group is held: err = %v, want ErrConflict", err)
	}
	p, err := s.Kube.GetKusoProject(context.Background(), "kuso", "shop")
	if err != nil || !kube.ProjectDeleting(p) {
		t.Fatalf("project = %v, %v; want it kept and marked", p, err)
	}
	if err := s.saveEnvGroupOp(context.Background(), "shop", "staging", newEnvGroupOp(EnvGroupOpCreate, 1)); !errors.Is(err, ErrConflict) {
		t.Fatalf("new operation on a deleting project: err = %v, want ErrConflict", err)
	}
	var resumed atomic.Bool
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("get", "kusoprojects", func(k8stesting.Action) (bool, runtime.Object, error) {
		resumed.Store(true)
		return false, nil, nil
	})
	s.resumeEnvGroupOps(context.Background(), time.Now())
	if resumed.Load() {
		t.Fatal("the leader took up an operation of a project being deleted")
	}

	held.Release(context.Background())
	if err := s.DeleteWithOptions(context.Background(), "shop", DeleteProjectOptions{}); err != nil {
		t.Fatalf("delete after the operation stopped: %v", err)
	}
}
