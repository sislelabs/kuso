package previewdb

import (
	"context"
	"errors"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// A create that fails is tried again, and one that failed only for the caller
// (the Job is there) doesn't run the migration twice.
func TestMigrate_FailedJobCreateIsRetriedOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		created bool
		fail    string // image whose first create errors
	}{
		{"new image, refused", false, "registry/app:new"},
		{"new image, created but timed out", true, "registry/app:new"},
		{"seeded image, refused", false, "registry/app:old"},
		{"seeded image, created but timed out", true, "registry/app:old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := previewEnvCR("alpha-web-pr-7", []string{"alpha-pg-pr-7-conn"}, []string{"migrate"}, "old")
			env.Labels = map[string]string{kube.LabelEnv: "preview-pr-7"}
			c := newFakeCloner(t, &env)
			c.migrateEvery = 5 * time.Millisecond
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.BaseCtx = ctx
			cs := c.Kube.Clientset.(*kubefake.Clientset)
			failed := make(chan struct{})
			done := false
			cs.PrependReactor("create", "jobs", func(a k8stesting.Action) (bool, runtime.Object, error) {
				j := a.(k8stesting.CreateAction).GetObject().(*batchv1.Job)
				j.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
				if j.Spec.Template.Spec.Containers[0].Image != tc.fail || done {
					return false, nil, nil
				}
				done = true
				defer close(failed)
				if tc.created {
					if err := cs.Tracker().Create(batchv1.SchemeGroupVersion.WithResource("jobs"), j, "kuso"); err != nil {
						t.Error(err)
					}
				}
				return true, nil, errors.New("etcdserver: request timed out")
			})
			images := func() map[string]int {
				jobs, err := cs.BatchV1().Jobs("kuso").List(ctx, metav1.ListOptions{})
				if err != nil {
					t.Fatal(err)
				}
				out := map[string]int{}
				for _, j := range jobs.Items {
					out[j.Spec.Template.Spec.Containers[0].Image]++
				}
				return out
			}
			waitFor := func(image string) {
				t.Helper()
				for end := time.Now().Add(10 * time.Second); images()[image] == 0; time.Sleep(5 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("no migrate job for %s; have %v", image, images())
					}
				}
			}
			c.migrateAfterSeed(ctx, "kuso", "alpha", "preview-pr-7", "alpha-pg-pr-7", 1)
			waitFor("registry/app:old")
			// Job names carry the time in seconds: past this one, a second
			// Job for the same image gets a name of its own.
			time.Sleep(1100 * time.Millisecond)
			if _, err := c.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", env.Name, func(e *kube.KusoEnvironment) error {
				e.Spec.Image.Tag = "new"
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			<-failed
			waitFor("registry/app:new")
			time.Sleep(1100 * time.Millisecond)
			if got := images(); got["registry/app:old"] != 1 || got["registry/app:new"] != 1 {
				t.Fatalf("migrate jobs per image = %v, want one each", got)
			}
		})
	}
}
