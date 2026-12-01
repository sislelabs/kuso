package addons

import (
	"context"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

func opCalls(s *Service) map[string]func() error {
	ctx := context.Background()
	return map[string]func() error{
		"rotate":     func() error { _, err := s.RotateDBPassword(ctx, "alpha", "db"); return err },
		"pitr":       func() error { _, err := s.SetPITR(ctx, "alpha", "db", true); return err },
		"tls":        func() error { v := "require"; _, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{TLS: &v}); return err },
		"size":       func() error { v := "large"; _, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{Size: &v}); return err },
		"placement":  func() error { return s.SetPlacement(ctx, "alpha", "db", &kube.KusoPlacement{Nodes: []string{"n1"}}) },
		"restart":    func() error { _, err := s.Restart(ctx, "alpha", "db"); return err },
		"delete":     func() error { return s.Delete(ctx, "alpha", "db") },
		"revert":     func() error { return s.RevertAddon(ctx, "alpha", "db", []byte(`{"tls":"require"}`)) },
		"purge kept": func() error { return s.DeleteWith(ctx, "alpha", "gone", DeleteOptions{PurgeData: true}) },
		"reattach":   func() error { _, err := s.Reattach(ctx, "alpha", "gone", ReattachRequest{}); return err },
		"add":        func() error { _, err := s.Add(ctx, "alpha", CreateAddonRequest{Name: "gone", Kind: "redis"}); return err },
	}
}

func opFixture(t *testing.T) *rotationFixture {
	f := newRotationFixture(t, "postgres", false)
	ctx := context.Background()
	if _, err := f.cs.CoreV1().Nodes().Create(ctx, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kubernetes.io/hostname": "n1"}},
		Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cs.AppsV1().StatefulSets("kuso").Create(ctx, &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, pod := range []string{"alpha-db-0"} {
		p, _ := f.cs.CoreV1().Pods("kuso").Get(ctx, pod, metav1.GetOptions{})
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
		if _, err := f.cs.CoreV1().Pods("kuso").UpdateStatus(ctx, p, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

// Every operation on an addon goes through its lock.
func TestAddonOps_RefusedWhileAnotherIsUnderWay(t *testing.T) {
	ctx := context.Background()
	for name := range opCalls(nil) {
		t.Run(name, func(t *testing.T) {
			f := opFixture(t)
			for _, a := range []string{"alpha-db", "alpha-gone"} {
				if _, err := addonop.For(f.s.Kube).Lock(ctx, "kuso", a, addonop.Image, time.Minute); err != nil {
					t.Fatal(err)
				}
			}
			if err := opCalls(f.s)[name](); !errors.Is(err, addonop.ErrBusy) || !errors.Is(err, ErrConflict) {
				t.Errorf("err = %v, want a conflict saying the addon is busy", err)
			}
			if f.connPw() != "old" {
				t.Error("the password changed")
			}
		})
	}
}

// A restore outlives the request that started it.
func TestAddonOps_RefusedWhileARestoreRuns(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"rotate", "pitr", "tls", "size", "placement", "restart", "delete", "revert"} {
		t.Run(name, func(t *testing.T) {
			f := opFixture(t)
			if _, err := f.cs.BatchV1().Jobs("kuso").Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "kuso", Labels: map[string]string{
				"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": "alpha-db"}}}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			if err := opCalls(f.s)[name](); !errors.Is(err, addonop.ErrBusy) {
				t.Errorf("err = %v, want busy", err)
			}
			if _, err := addonop.For(f.s.Kube).Lock(ctx, "kuso", "alpha-db", addonop.Image, time.Minute); err != nil {
				t.Errorf("a refused %s kept the lock: %v", name, err)
			}
		})
	}
}

// Nothing in the way, nothing refused, and the lock is given back.
func TestAddonOps_ReleaseTheirLock(t *testing.T) {
	ctx := context.Background()
	for name := range opCalls(nil) {
		t.Run(name, func(t *testing.T) {
			f := opFixture(t)
			if err := opCalls(f.s)[name](); errors.Is(err, addonop.ErrBusy) {
				t.Fatal(err)
			}
			list, err := f.cs.CoreV1().Secrets("kuso").List(ctx, metav1.ListOptions{LabelSelector: "kuso.sislelabs.com/addon-operation"})
			if err != nil || len(list.Items) != 0 {
				t.Errorf("left %d locks, err %v", len(list.Items), err)
			}
		})
	}
}

// A settings change that restarts nothing doesn't wait, and neither does a
// repair: it keeps the password, and fixes an addon nobody can log in to.
func TestAddonOps_HarmlessChangesDontWait(t *testing.T) {
	ctx := context.Background()
	f := opFixture(t)
	if _, err := f.cs.BatchV1().Jobs("kuso").Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Namespace: "kuso", Labels: map[string]string{
		"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": "alpha-db"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	days, tls := 7, ""
	if _, err := f.s.Update(ctx, "alpha", "db", UpdateAddonRequest{TLS: &tls, Backup: &UpdateBackupPatch{RetentionDays: &days}}); err != nil {
		t.Error(err)
	}
	if err := f.s.RepairPassword(ctx, "alpha", "db"); err != nil {
		t.Error(err)
	}
}
