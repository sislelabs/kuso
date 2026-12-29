package projects

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
	"kuso/server/internal/kube/kubetest"
)

const opCRDs = "/apis/application.kuso.sislelabs.com/v1alpha1/"

func putCR(srv *kubetest.Server, plural, kind, name string, labels, spec map[string]any) {
	labels[labelProject] = "shop"
	spec["project"] = "shop"
	srv.Put(opCRDs+plural, map[string]any{
		"apiVersion": "application.kuso.sislelabs.com/v1alpha1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": "kuso", "labels": labels}, "spec": spec,
	})
}

// groupFixture is project "shop" of n services with a cron each and one
// addon, over an apiserver.
func groupFixture(t *testing.T, n int) (*Service, *kubetest.Server) {
	t.Helper()
	srv, cfg := kubetest.NewServer(t)
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	putCR(srv, "kusoprojects", "KusoProject", "shop", map[string]any{}, map[string]any{"baseDomain": "shop.example.com"})
	putCR(srv, "kusoaddons", "KusoAddon", "shop-db", map[string]any{}, map[string]any{"kind": "postgres"})
	for i := range n {
		short := fmt.Sprintf("s%02d", i)
		fqn := "shop-" + short
		putCR(srv, "kusoservices", "KusoService", fqn, map[string]any{labelService: short}, map[string]any{"port": int64(8080)})
		putCR(srv, "kusoenvironments", "KusoEnvironment", fqn+"-production",
			map[string]any{labelService: short, labelEnv: "production"},
			map[string]any{"service": fqn, "kind": "production", "host": short + ".shop.example.com"})
		putCR(srv, "kusocrons", "KusoCron", fqn+"-nightly", map[string]any{"kuso.sislelabs.com/cron": "nightly"},
			map[string]any{"service": fqn, "schedule": "0 3 * * *"})
		srv.Put("/api/v1/secrets", map[string]any{"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": fqn + "-secrets", "namespace": "kuso", "labels": map[string]any{labelProject: "shop"}},
			"data":     map[string]any{"K": "dg=="}})
	}
	return New(&kube.Client{Clientset: cs, Dynamic: dyn, Config: cfg}, "kuso"), srv
}

// leftOf lists what is left of the group.
func leftOf(srv *kubetest.Server, group string, kinds ...string) []string {
	var out []string
	for _, r := range kinds {
		for _, n := range srv.Names(r) {
			if strings.Contains(n, "-"+group) && !strings.HasSuffix(n, addonop.LockSuffix) {
				out = append(out, n)
			}
		}
	}
	return out
}

// A delete leaves the crons to the garbage collector and the Secrets to
// hooks; a rollback removes both itself.
var (
	ownCRs     = []string{opCRDs + "kusoservices", opCRDs + "kusoenvironments", opCRDs + "kusoaddons"}
	allOfGroup = append(slices.Clone(ownCRs), opCRDs+"kusocrons", "/api/v1/secrets")
)

func slowWrites(d time.Duration) func(verb, path string) int {
	return func(verb, path string) int {
		if (verb == "create" || verb == "delete") && strings.Contains(path, "/kuso") {
			time.Sleep(d)
		}
		return 0
	}
}

func opOf(t *testing.T, s *Service, group string) *EnvGroupOperation {
	t.Helper()
	g, err := s.GetEnvGroup(context.Background(), "shop", group)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return g.Operation
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("%s: not within 20s", what)
}

// S4-02: creating or deleting a group had five seconds.
func TestEnvGroupOutlivesItsRequest(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 12)
	srv.Before(slowWrites(10 * time.Millisecond))
	short := func() context.Context {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		t.Cleanup(cancel)
		return ctx
	}
	if _, err := s.CreateEnvGroup(short(), "shop", CreateEnvGroupRequest{Name: "demo"}); !errors.Is(err, ErrOperationPending) {
		t.Fatalf("create: %v, want ErrOperationPending", err)
	}
	op := opOf(t, s, "demo")
	if op == nil || op.Kind != EnvGroupOpCreate || op.State != OpRunning || op.Total != 12 || op.Done >= 12 {
		t.Fatalf("operation = %+v, want a running create of 12", op)
	}
	if groups, err := s.ListEnvGroups(context.Background(), "shop"); err != nil || !slices.ContainsFunc(groups, func(g EnvGroupSummary) bool { return g.Name == "demo" }) {
		t.Errorf("a group being created is not listed (%v)", err)
	}
	waitFor(t, "create", func() bool { o := opOf(t, s, "demo"); return o != nil && o.State == OpSucceeded })
	g, err := s.GetEnvGroup(context.Background(), "shop", "demo")
	if err != nil || len(g.Services) != 12 || len(g.Addons) != 1 || g.Operation.Done != 12 {
		t.Fatalf("group = %+v, %v", g, err)
	}

	if err := s.DeleteEnvGroup(short(), "shop", "demo"); !errors.Is(err, ErrOperationPending) {
		t.Fatalf("delete: %v, want ErrOperationPending", err)
	}
	if op := opOf(t, s, "demo"); op == nil || op.Kind != EnvGroupOpDelete || op.State != OpRunning || op.Total != 12 {
		t.Fatalf("operation = %+v, want a running delete of 12", op)
	}
	waitFor(t, "delete", func() bool { return opOf(t, s, "demo") == nil })
	if left := leftOf(srv, "demo", ownCRs...); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A failed create is undone whether or not its request is still there, and
// takes nothing with it that it didn't make.
func TestEnvGroupRollbackOutlivesTheRequest(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 12)
	slow := slowWrites(10 * time.Millisecond)
	var once sync.Once
	srv.Before(func(verb, path string) int {
		slow(verb, path)
		if verb == "create" && strings.Contains(path, "kusoenvironments") {
			// Someone adds an env of that name to another service.
			once.Do(func() {
				putCR(srv, "kusoenvironments", "KusoEnvironment", "shop-extra-demo", map[string]any{labelService: "extra", labelEnv: "demo"}, map[string]any{"service": "shop-extra"})
			})
		}
		if verb == "create" && strings.Contains(path, "kusoenvironments") && len(srv.Names(opCRDs+"kusoenvironments")) > 20 {
			return 500
		}
		return 0
	})
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := s.CreateEnvGroup(ctx, "shop", CreateEnvGroupRequest{Name: "demo"}); !errors.Is(err, ErrOperationPending) {
		t.Fatalf("create: %v, want ErrOperationPending", err)
	}
	waitFor(t, "failed create", func() bool { o := opOf(t, s, "demo"); return o != nil && o.State == OpFailed })
	if left := leftOf(srv, "demo", allOfGroup...); !slices.Equal(left, []string{"kuso/shop-extra-demo"}) {
		t.Errorf("left behind: %v, want only the env that isn't the group's", left)
	}
	if op := opOf(t, s, "demo"); !strings.Contains(op.Error, "clone env for") || strings.Contains(op.Error, "kube:") {
		t.Errorf("error = %q, want the step and no kube detail", op.Error)
	}
	srv.Before(nil)
	s.resumeEnvGroupOps(context.Background(), time.Now())
	if _, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").Get(context.Background(), "shop-extra-demo", metav1.GetOptions{}); err != nil {
		t.Errorf("the other env: %v", err)
	}
	if err := s.Kube.DeleteKusoEnvironment(context.Background(), "kuso", "shop-extra-demo"); err != nil {
		t.Fatal(err)
	}
	if groups, _ := s.ListEnvGroups(context.Background(), "shop"); slices.ContainsFunc(groups, func(g EnvGroupSummary) bool { return g.Name == "demo" }) {
		t.Error("a create that failed is listed as a group")
	}
	if _, err := s.CreateEnvGroup(context.Background(), "shop", CreateEnvGroupRequest{Name: "demo"}); err != nil {
		t.Errorf("create after a failed one: %v", err)
	}
}

// crash leaves the group as a server does that died while cloning s03.
func crash(t *testing.T, s *Service) (kept map[string]string) {
	t.Helper()
	ctx := context.Background()
	req := CreateEnvGroupRequest{Name: "demo"}
	if _, err := s.CreateEnvGroup(ctx, "shop", req); err != nil {
		t.Fatal(err)
	}
	for gvr, names := range map[string][]string{
		"kusocrons":        {"shop-s03-demo-nightly"},
		"kusoenvironments": {"shop-s03-demo-production"},
	} {
		for _, n := range names {
			if err := s.Kube.Dynamic.Resource(kube.GVRServices.GroupVersion().WithResource(gvr)).Namespace("kuso").Delete(ctx, n, metav1.DeleteOptions{}); err != nil {
				t.Fatalf("%s %s: %v", gvr, n, err)
			}
		}
	}
	p, err := s.Kube.GetKusoProject(ctx, "kuso", "shop")
	if err != nil {
		t.Fatal(err)
	}
	op := envGroupOpsOf(p.Annotations)["demo"]
	op.State, op.FinishedAt, op.Request = OpRunning, nil, &req
	if err := s.saveEnvGroupOp(ctx, "shop", "demo", op); err != nil {
		t.Fatal(err)
	}
	kept = map[string]string{}
	list, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace("kuso").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range list.Items {
		kept[list.Items[i].GetName()] = string(list.Items[i].GetUID())
	}
	return kept
}

func TestEnvGroupCreateIsTakenUpAfterACrash(t *testing.T) {
	s, _ := groupFixture(t, 5)
	ctx := context.Background()
	kept := crash(t, s)

	// Not while its server is alive.
	defer func(d time.Duration) { envLockWait = d }(envLockWait)
	envLockWait = 0
	l, err := addonop.For(s.Kube).Lock(ctx, "kuso", envGroupLock("shop", "demo"), "environment create", addonop.KeepTTL)
	if err != nil {
		t.Fatal(err)
	}
	s.resumeEnvGroupOps(ctx, time.Now())
	if op := opOf(t, s, "demo"); op.State != OpRunning || op.Attempts != 0 {
		t.Fatalf("an operation whose lock is held was touched: %+v", op)
	}
	l.Release(ctx)

	s.resumeEnvGroupOps(ctx, time.Now())
	if op := opOf(t, s, "demo"); op == nil || op.State != OpSucceeded {
		t.Fatalf("operation = %+v, want succeeded", op)
	}
	for _, n := range []string{"shop-s03-demo-production", "shop-s04-demo-production"} {
		if _, err := s.Kube.GetKusoEnvironment(ctx, "kuso", n); err != nil {
			t.Errorf("%s: %v", n, err)
		}
	}
	if _, err := s.Kube.GetKusoCron(ctx, "kuso", "shop-s03-demo-nightly"); err != nil {
		t.Error(err)
	}
	for n, uid := range kept {
		if e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", n); err != nil || string(e.UID) != uid {
			t.Errorf("%s was replaced (%v)", n, err)
		}
	}
}

func TestEnvGroupDeleteIsTakenUpAfterACrash(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 4)
	ctx := context.Background()
	if _, err := s.CreateEnvGroup(ctx, "shop", CreateEnvGroupRequest{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteService(ctx, "shop", "s01-demo"); err != nil {
		t.Fatal(err)
	}
	if err := s.saveEnvGroupOp(ctx, "shop", "demo", newEnvGroupOp(EnvGroupOpDelete, 4)); err != nil {
		t.Fatal(err)
	}
	s.resumeEnvGroupOps(ctx, time.Now())
	if left := leftOf(srv, "demo", ownCRs...); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	if op := opOf(t, s, "demo"); op != nil {
		t.Errorf("operation = %+v, want none", op)
	}
}

// What can't be taken up is undone, at once when the reason stays.
func TestEnvGroupResumeThatIsRefusedRollsBack(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 5)
	ctx := context.Background()
	crash(t, s)
	for i := range 5 {
		if err := s.Kube.DeleteKusoService(ctx, "kuso", fmt.Sprintf("shop-s%02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	s.resumeEnvGroupOps(ctx, time.Now())
	if op := opOf(t, s, "demo"); op == nil || op.State != OpFailed || op.Error == "" {
		t.Fatalf("operation = %+v, want failed", op)
	}
	if left := leftOf(srv, "demo", allOfGroup...); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestEnvGroupResumeRetriesWhatMayPass(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 5)
	ctx := context.Background()
	crash(t, s)
	srv.Before(func(verb, path string) int {
		if verb == "list" && strings.Contains(path, "kusocrons") {
			return 500
		}
		return 0
	})
	for range 2 {
		s.resumeEnvGroupOps(ctx, time.Now())
	}
	// Listing crons failed before anything was made: nothing to undo yet.
	if op := opOf(t, s, "demo"); op == nil || op.State != OpRunning || op.Attempts != 2 {
		t.Fatalf("operation = %+v, want running after 2 attempts", op)
	}
	srv.Before(nil)
	s.resumeEnvGroupOps(ctx, time.Now())
	if op := opOf(t, s, "demo"); op == nil || op.State != OpSucceeded {
		t.Fatalf("operation = %+v, want succeeded", op)
	}
}

// A finished operation can be asked about for an hour.
func TestEnvGroupOperationIsForgotten(t *testing.T) {
	t.Parallel()
	s, _ := groupFixture(t, 1)
	ctx := context.Background()
	if _, err := s.CreateEnvGroup(ctx, "shop", CreateEnvGroupRequest{Name: "demo"}); err != nil {
		t.Fatal(err)
	}
	s.resumeEnvGroupOps(ctx, time.Now())
	if opOf(t, s, "demo") == nil {
		t.Fatal("forgotten at once")
	}
	s.resumeEnvGroupOps(ctx, time.Now().Add(2*time.Hour))
	if op := opOf(t, s, "demo"); op != nil {
		t.Errorf("operation = %+v, want none", op)
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "shop-s00-demo"); apierrors.IsNotFound(err) {
		t.Error("the group went with its record")
	}
}

// A caller whose request ends before the operation is recorded must not be
// told it is pending: a client polling right after would find nothing.
func TestEnvGroupPendingOnlyOnceRecorded(t *testing.T) {
	t.Parallel()
	s, srv := groupFixture(t, 3)
	srv.Before(func(verb, path string) int {
		if verb == "update" && strings.Contains(path, "kusoprojects") {
			time.Sleep(300 * time.Millisecond)
		}
		return 0
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.CreateEnvGroup(ctx, "shop", CreateEnvGroupRequest{Name: "demo"})
	if errors.Is(err, ErrOperationPending) && opOf(t, s, "demo") == nil {
		t.Fatal("answered pending before the operation could be seen")
	}
	srv.Before(nil)
	waitFor(t, "create", func() bool { o := opOf(t, s, "demo"); return o == nil || o.State != OpRunning })
}
