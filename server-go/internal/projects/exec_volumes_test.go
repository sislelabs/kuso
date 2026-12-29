package projects

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

func TestVolumeExecFields(t *testing.T) {
	t.Parallel()
	disk := func(name string) *corev1.PersistentVolumeClaim {
		return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}}
	}
	k := &kube.Client{Clientset: kubefake.NewClientset(disk("p1-web-production-uploads"), disk("p1-web-production-old"), disk("p1-api-production-cache"))}
	svc := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{Name: "p1-web", Namespace: "kuso"},
		Spec:       kube.KusoServiceSpec{Volumes: []kube.KusoVolume{{Name: "uploads", MountPath: "/data/uploads"}}},
	}
	for name, c := range map[string]struct {
		next []VolumePatch
		want bool
	}{
		"unchanged":                 {[]VolumePatch{{Name: "uploads", MountPath: "/data/uploads/"}}, false},
		"resized":                   {[]VolumePatch{{Name: "uploads", MountPath: "/data/uploads", SizeGi: 9}}, false},
		"removed":                   {nil, false},
		"new disk":                  {[]VolumePatch{{Name: "uploads", MountPath: "/data/uploads"}, {Name: "fresh", MountPath: "/x"}}, false},
		"another service's":         {[]VolumePatch{{Name: "cache", MountPath: "/x"}}, false},
		"uploads moved onto code":   {[]VolumePatch{{Name: "uploads", MountPath: "/app/node_modules"}}, true},
		"kept disk mounted on code": {[]VolumePatch{{Name: "old", MountPath: "/app/node_modules"}}, true},
	} {
		if got := VolumeExecFields(context.Background(), k, svc, &c.next); (len(got) > 0) != c.want {
			t.Errorf("%s: %v, want flagged %v", name, got, c.want)
		}
	}
	// Removed first, added back elsewhere.
	svc.Spec.Volumes = nil
	if got := VolumeExecFields(context.Background(), k, svc, &[]VolumePatch{{Name: "uploads", MountPath: "/app"}}); len(got) == 0 {
		t.Error("re-adding a removed volume at another path not flagged")
	}
	if got := VolumeExecFields(context.Background(), k, svc, nil); got != nil {
		t.Errorf("a patch without volumes: %v", got)
	}
}
