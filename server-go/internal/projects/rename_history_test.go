package projects

import (
	"context"
	"errors"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
)

func TestRenameService_BringsItsBuilds(t *testing.T) {
	t.Parallel()
	s, _ := renameFixture(t, kube.KusoServiceSpec{Project: "alpha", Port: 3000})
	ctx := context.Background()
	for _, svc := range []string{"web", "worker"} {
		b := &kube.KusoBuild{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-" + svc + "-1", Labels: map[string]string{labelProject: "alpha", labelService: "alpha-" + svc},
				Annotations: map[string]string{"kuso.sislelabs.com/build-phase": "succeeded"}, OwnerReferences: []metav1.OwnerReference{{Kind: "KusoService", Name: "alpha-" + svc, UID: "old"}}},
			Spec: kube.KusoBuildSpec{Project: "alpha", Service: "alpha-" + svc, Done: true, Image: &kube.KusoImage{Repository: "reg/alpha/" + svc, Tag: "t"}},
		}
		if _, err := s.Kube.CreateKusoBuild(ctx, "kuso", b); err != nil {
			t.Fatal(err)
		}
	}
	var moved []string
	fail := true
	s.HistoryRenamed = func(_ context.Context, project, from, to string, _, _ time.Time) error {
		if fail {
			return errors.New("database is away")
		}
		moved = append(moved, project+"/"+from+">"+to)
		return nil
	}
	if _, err := s.RenameService(ctx, "alpha", "web", "api"); err != nil {
		t.Fatalf("the service is renamed even when its history has to wait: %v", err)
	}
	b, err := s.Kube.GetKusoBuild(ctx, "kuso", "alpha-web-1")
	if err != nil {
		t.Fatal(err)
	}
	if b.Spec.Service != "alpha-api" || b.Labels[labelService] != "alpha-api" || len(b.OwnerReferences) != 1 || b.OwnerReferences[0].Name != "alpha-api" {
		t.Errorf("build stayed with the old name: service %s labels %v owners %v", b.Spec.Service, b.Labels, b.OwnerReferences)
	}
	if b.Spec.Image.Repository != "reg/alpha/web" {
		t.Errorf("image repository = %s, but the image is still where it was pushed", b.Spec.Image.Repository)
	}
	if other, err := s.Kube.GetKusoBuild(ctx, "kuso", "alpha-worker-1"); err != nil || other.Spec.Service != "alpha-worker" {
		t.Errorf("another service's build moved: %+v %v", other, err)
	}
	// Another service takes the old name before the history has moved.
	taker := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: "alpha-web", Labels: map[string]string{labelProject: "alpha"}, CreationTimestamp: metav1.NewTime(time.Now().Add(time.Second))}, Spec: kube.KusoServiceSpec{Project: "alpha"}}
	if _, err := s.Kube.CreateKusoService(ctx, "kuso", taker); err != nil {
		t.Fatal(err)
	}
	fail = false
	s.repairRenames(ctx)
	s.repairRenames(ctx)
	if len(moved) != 1 || moved[0] != "alpha/web>api" {
		t.Errorf("history moves = %v, want one retry", moved)
	}
	if _, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api"); err != nil {
		t.Errorf("the repair removed the renamed service: %v", err)
	}
}

// A finished rename whose marker was never dropped must not be undone once
// another service has the old name.
func TestRepairRename_OldNameTakenByAnotherService(t *testing.T) {
	t.Parallel()
	s, _ := renameFixture(t, kube.KusoServiceSpec{Project: "alpha", Port: 3000})
	ctx := context.Background()
	made := time.Now().Add(-time.Hour)
	for name, at := range map[string]time.Time{"alpha-api": made, "alpha-new": made.Add(time.Minute)} {
		svc := &kube.KusoService{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{labelProject: "alpha"}, CreationTimestamp: metav1.NewTime(at), Annotations: map[string]string{}}, Spec: kube.KusoServiceSpec{Project: "alpha"}}
		if name == "alpha-api" {
			svc.Annotations[annRenamedFrom] = "new"
		}
		if _, err := s.Kube.CreateKusoService(ctx, "kuso", svc); err != nil {
			t.Fatal(err)
		}
	}
	s.repairRenames(ctx)
	api, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-api")
	if err != nil {
		t.Fatalf("the renamed service is gone: %v", err)
	}
	if api.Annotations[annRenamedFrom] != "" {
		t.Error("the marker is still there")
	}
}
