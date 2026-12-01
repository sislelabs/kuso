package releaserun

import (
	"context"
	"errors"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// A hook doesn't start on a database a restore is writing to, and what it
// started keeps the next restore out.
func TestRun_WaitsForARestore(t *testing.T) {
	old := migrateLockWait
	migrateLockWait = 0
	t.Cleanup(func() { migrateLockWait = old })
	ctx := context.Background()
	r, cs := guardRunner(t, guardAddon("acme-db", "postgres", "production"))
	env := guardEnv("production", []string{"acme-db-conn"})
	img := &kube.KusoImage{Repository: "reg/acme/web", Tag: "abc"}
	if _, err := cs.BatchV1().Jobs("kuso").Create(ctx, &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "r", Labels: map[string]string{
		"kuso.sislelabs.com/role": "restore", "kuso.sislelabs.com/restore-dest": "acme-db"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(ctx, "kuso", env, img); !errors.Is(err, addonop.ErrBusy) {
		t.Fatalf("err = %v, want busy", err)
	}
	if jobs, _ := cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{}); len(jobs.Items) != 1 {
		t.Fatal("the hook was started")
	}
	if err := cs.BatchV1().Jobs("kuso").Delete(ctx, "r", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, _ = r.Run(short, "kuso", env, img)
	if _, err := addonop.For(r.Kube).Begin(ctx, "kuso", "acme-db", addonop.Restore, time.Minute); !errors.Is(err, addonop.ErrBusy) {
		t.Errorf("restore during the hook: %v", err)
	}
}
