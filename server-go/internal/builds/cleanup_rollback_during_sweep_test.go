package builds

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

// rollbackDuringSweep rolls the env back to an aged-out tag after the first
// delete, as a user can while a sweep runs for minutes.
type rollbackDuringSweep struct {
	*fakeDeleter
	rollback func()
}

func (r *rollbackDuringSweep) DeleteImageTag(ctx context.Context, repo, tag string) error {
	err := r.fakeDeleter.DeleteImageTag(ctx, repo, tag)
	if r.rollback != nil {
		r.rollback()
		r.rollback = nil
	}
	return err
}

// C-10: the protected set is read once; a rollback during the pass to a tag
// still to be swept must keep its image.
func TestSweepImagesPastWindow_RollbackDuringTheSweep(t *testing.T) {
	t.Parallel()
	const reg = "kuso-registry.kuso.svc.cluster.local:5000"
	s := fakeService(t, typedSeed(kube.GVREnvironments, "KusoEnvironment", &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-web-production", Namespace: "kuso", Labels: map[string]string{kube.LabelProject: "alpha"}},
		Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production",
			Image: &kube.KusoImage{Repository: reg + "/alpha/web", Tag: "v3"}},
	}))
	rows := []ArchivedImageRecord{
		{BuildName: "alpha-web-v0", Project: "alpha", Service: "web", ImageTag: "v0", Status: "succeeded", CreatedAt: time.Unix(100, 0)},
		{BuildName: "alpha-web-v1", Project: "alpha", Service: "web", ImageTag: "v1", Status: "succeeded", CreatedAt: time.Unix(200, 0)},
		{BuildName: "alpha-web-v2", Project: "alpha", Service: "web", ImageTag: "v2", Status: "succeeded", CreatedAt: time.Unix(300, 0)},
		{BuildName: "alpha-web-v3", Project: "alpha", Service: "web", ImageTag: "v3", Status: "succeeded", CreatedAt: time.Unix(400, 0)},
	}
	ctx := context.Background()
	del := &rollbackDuringSweep{fakeDeleter: &fakeDeleter{digests: map[string]string{}}}
	var first string
	del.rollback = func() {
		first = del.deleted[0]
		back := "v1"
		if first == "alpha/web:v1" {
			back = "v2"
		}
		if _, err := s.Kube.UpdateKusoEnvironmentWithRetry(ctx, "kuso", "alpha-web-production", func(e *kube.KusoEnvironment) error {
			e.Spec.Image.Tag = back
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
	if _, err := SweepImagesPastWindow(ctx, s.Kube, "kuso", &fakeArchivedLister{rows: rows}, del, 1, nil); err != nil {
		t.Fatal(err)
	}
	e, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "alpha-web-production")
	for _, d := range del.deleted {
		if d == "alpha/web:"+e.Spec.Image.Tag {
			t.Fatalf("swept %s, which production was rolled back to during the sweep (deleted %v)", d, del.deleted)
		}
	}
	if len(del.deleted) != 2 {
		t.Errorf("deleted %v, want the two old tags nothing runs", del.deleted)
	}
}
