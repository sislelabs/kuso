package backuphealth

import (
	"fmt"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// A health sweep costs the same handful of API requests however many addons
// there are.
func TestComputeAddonsRequestsDoNotGrow(t *testing.T) {
	t.Parallel()
	requests := func(n int) int {
		var crs []*unstructured.Unstructured
		for i := range n {
			crs = append(crs, addonCR(t, fmt.Sprintf("a-pg%d", i), "a", kube.KusoAddonSpec{Kind: "postgres", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}}))
		}
		kc := instanceKube(t, crs)
		cs := kc.Clientset.(*kubefake.Clientset)
		for i := range n {
			if _, err := cs.BatchV1().CronJobs("kuso").Create(t.Context(), &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("a-pg%d-backup", i), Namespace: "kuso"}}, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		cs.ClearActions()
		rows, complete := ComputeAddons(t.Context(), kc, "kuso")
		if !complete || len(rows) != n || !rows[0].CronJobPresent {
			t.Fatalf("%d addons: complete=%v rows=%d %+v", n, complete, len(rows), rows[0])
		}
		return len(cs.Actions())
	}
	if few, many := requests(2), requests(60); many != few {
		t.Errorf("2 addons cost %d requests, 60 cost %d", few, many)
	}
}
