package addons

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func TestCheckEngineVersion(t *testing.T) {
	t.Parallel()
	for v, ok := range map[string]bool{"": true, "16": true, "17.2": true, "18-alpine": true, "99": false, "9.6": false} {
		if err := checkEngineVersion("postgres", v); (err == nil) != ok {
			t.Errorf("postgres %q: %v", v, err)
		}
	}
	if err := checkEngineVersion("redis", "99"); err != nil {
		t.Error(err)
	}
	s := fakeService(t)
	if _, err := s.Add(context.Background(), "alpha", CreateAddonRequest{Name: "db", Kind: "postgres", Version: "99"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("Add accepted Postgres 99: %v", err)
	}
}

func pullingPod(age time.Duration) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-0", Namespace: "kuso", Labels: map[string]string{"app.kubernetes.io/instance": "alpha-db"},
			CreationTimestamp: metav1.NewTime(time.Now().Add(-age))},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "postgres", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}}}}},
	}
}

func TestUpdateVersionOnlyBeforeTheFirstStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	v := "17"
	build := func(objs ...runtime.Object) *Service {
		a := seedAddon("alpha", "db", "postgres")
		a.obj.SetCreationTimestamp(metav1.NewTime(time.Now().Add(-time.Hour)))
		s := fakeService(t, a)
		s.Kube.Clientset = k8sfake.NewSimpleClientset(objs...)
		return s
	}
	ran := pullingPod(time.Hour)
	ran.Status.ContainerStatuses[0].RestartCount = 1
	oldDisk := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-alpha-db-0", Namespace: "kuso",
		Labels: map[string]string{"app.kubernetes.io/instance": "alpha-db", "app.kubernetes.io/name": "kusoaddon"}, CreationTimestamp: metav1.NewTime(time.Now().Add(-48 * time.Hour))}}
	for name, s := range map[string]*Service{
		"has run":                     build(ran),
		"replaced later (moved node)": build(pullingPod(time.Minute)),
		"disk from an earlier addon":  build(pullingPod(time.Hour), oldDisk),
		"no pods":                     build(),
	} {
		if _, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{Version: &v}); !errors.Is(err, ErrConflict) {
			t.Errorf("%s: err = %v, want ErrConflict", name, err)
		}
	}

	s := build(pullingPod(time.Hour))
	bad := "99"
	if _, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{Version: &bad}); !errors.Is(err, ErrInvalid) {
		t.Errorf("99: %v", err)
	}
	got, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{Version: &v})
	if err != nil || got.Spec.Version != "17" {
		t.Fatalf("%+v, %v", got, err)
	}
	left, _ := s.Kube.Clientset.CoreV1().Pods("kuso").List(ctx, metav1.ListOptions{})
	if len(left.Items) != 0 {
		t.Error("the stuck pod was kept, so the StatefulSet never rolls to the new version")
	}
	// The replacement pod can't pull either: still changeable.
	if _, err := s.Kube.Clientset.CoreV1().Pods("kuso").Create(ctx, pullingPod(0), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	v = "16"
	if _, err := s.Update(ctx, "alpha", "db", UpdateAddonRequest{Version: &v}); err != nil {
		t.Errorf("second change: %v", err)
	}
}
