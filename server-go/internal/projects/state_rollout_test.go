package projects

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/kube"
)

// Deploying the fix for a crashing version: the pods still crash-looping
// are the version being replaced.
func TestRollupState_OldPodsCrashingDuringARollout(t *testing.T) {
	t.Parallel()
	const env = "alpha-web-production"
	pod := func(name, hash string, age time.Duration, app corev1.ContainerStatus) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: "kuso", Name: name, CreationTimestamp: metav1.NewTime(time.Now().Add(-age)),
				Labels: map[string]string{"app.kubernetes.io/instance": env, "pod-template-hash": hash}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "r:" + hash}}},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{app},
				Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse}}},
		}
	}
	crashing := corev1.ContainerStatus{Name: "app", RestartCount: 7, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}}
	starting := corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.Now()}}}
	oldPod := pod("old", "aaa", time.Hour, crashing)

	state := func(pods ...runtime.Object) any {
		c := &kube.Client{
			Clientset: kubefake.NewSimpleClientset(pods...),
			Dynamic: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				kube.GVRKuso: "KusoList", kube.GVRProjects: "KusoProjectList", kube.GVRServices: "KusoServiceList", kube.GVREnvironments: "KusoEnvironmentList",
				kube.GVRAddons: "KusoAddonList", kube.GVRBuilds: "KusoBuildList", kube.GVRCrons: "KusoCronList", kube.GVRRuns: "KusoRunList",
			}),
		}
		c.Cache = kube.NewCache(c)
		c.Cache.Start()
		t.Cleanup(c.Cache.Stop)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if !c.Cache.WaitForSync(ctx) {
			t.Fatal("cache did not sync")
		}
		e := &kube.KusoEnvironment{ObjectMeta: metav1.ObjectMeta{Name: env, Namespace: "kuso"}}
		e.Spec.Image = &kube.KusoImage{Repository: "r", Tag: "bbb"}
		(&Service{Kube: c}).populateRollupState(ctx, "kuso", e, nil)
		return e.Status["state"]
	}
	if got := state(oldPod); got != stateCrashLooping {
		t.Fatalf("state = %v without a rollout, want %s", got, stateCrashLooping)
	}
	if got := state(oldPod, pod("new", "bbb", 10*time.Second, starting)); got == stateCrashLooping {
		t.Errorf("state = %v while the fix is starting", got)
	}
}
